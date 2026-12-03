package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"ones.local/backend/internal/authz"
)

//go:embed builtin_holidays/*.json
var builtinHolidayCalendars embed.FS

var holidayRegionPattern = regexp.MustCompile(`^[A-Z]{2}(-[A-Z0-9]{1,10})?$`)

const (
	minHolidayCalendarYear = 1970
	maxHolidayCalendarYear = 2100
	maxHolidayCalendarDays = 366
	maxHolidayNameRunes    = 120
)

type HolidayCalendarDay struct {
	Date    string `json:"date"`
	Working bool   `json:"working"`
	Name    string `json:"name"`
}

type HolidayCalendarSummary struct {
	Region    string    `json:"region"`
	Year      int       `json:"year"`
	Revision  int64     `json:"revision"`
	DayCount  int       `json:"dayCount"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type HolidayCalendar struct {
	Region    string               `json:"region"`
	Year      int                  `json:"year"`
	Revision  int64                `json:"revision"`
	UpdatedAt time.Time            `json:"updatedAt"`
	Days      []HolidayCalendarDay `json:"days"`
}

type ReplaceHolidayCalendarInput struct {
	Days []HolidayCalendarDay `json:"days"`
}

type builtinHolidayCalendarFile struct {
	Region string               `json:"region"`
	Year   int                  `json:"year"`
	Days   []HolidayCalendarDay `json:"days"`
}

type regionalHolidayEntry struct {
	working bool
	name    string
}

type regionalHolidayLookup struct {
	years map[int]bool
	days  map[int64]regionalHolidayEntry
}

func (lookup *regionalHolidayLookup) hasYear(year int) bool {
	return lookup != nil && lookup.years[year]
}

func (lookup *regionalHolidayLookup) find(dayNumber int64) (regionalHolidayEntry, bool) {
	if lookup == nil {
		return regionalHolidayEntry{}, false
	}
	entry, ok := lookup.days[dayNumber]
	return entry, ok
}

func validHolidayRegion(region string) bool {
	return holidayRegionPattern.MatchString(region)
}

func normalizeHolidayCalendarInput(region string, year int, input ReplaceHolidayCalendarInput) (string, int, []HolidayCalendarDay, error) {
	region = strings.TrimSpace(region)
	if !validHolidayRegion(region) {
		return "", 0, nil, invalid("invalid_holiday_region", "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < minHolidayCalendarYear || year > maxHolidayCalendarYear {
		return "", 0, nil, invalid("invalid_holiday_year", "节假日年份须在 1970 至 2100 之间")
	}
	if len(input.Days) > maxHolidayCalendarDays {
		return "", 0, nil, invalid("invalid_holiday_calendar", "单年节假日条目最多 366 条")
	}
	seen := make(map[string]struct{}, len(input.Days))
	days := make([]HolidayCalendarDay, 0, len(input.Days))
	for _, day := range input.Days {
		dateText := strings.TrimSpace(day.Date)
		if !validScheduleDate(dateText) {
			return "", 0, nil, invalid("invalid_holiday_calendar", "节假日日期须为有效的 YYYY-MM-DD 格式")
		}
		parsed, _ := time.Parse(time.DateOnly, dateText)
		if parsed.Year() != year {
			return "", 0, nil, invalid("invalid_holiday_calendar", "节假日日期须全部落在指定年份内")
		}
		if _, dup := seen[dateText]; dup {
			return "", 0, nil, invalid("duplicate_holiday_date", "同一年份内不能包含重复的节假日日期")
		}
		seen[dateText] = struct{}{}
		name := strings.TrimSpace(day.Name)
		if name == "" || utf8.RuneCountInString(name) > maxHolidayNameRunes {
			return "", 0, nil, invalid("invalid_holiday_calendar", "节假日名称不能为空且不超过 120 个字符")
		}
		days = append(days, HolidayCalendarDay{Date: dateText, Working: day.Working, Name: name})
	}
	slices.SortFunc(days, func(left, right HolidayCalendarDay) int {
		return strings.Compare(left.Date, right.Date)
	})
	return region, year, days, nil
}

func requirePlatformAdmin(ctx context.Context, tx *sql.Tx, actor Principal) (uuid.UUID, error) {
	denied := &Error{Code: "platform_admin_required", Message: "需要平台管理员权限", Status: 403}
	subject, err := actor.AuthorizationSubject()
	if err != nil || subject.Kind() != authz.Member {
		return uuid.Nil, denied
	}
	scope, err := authz.NewPlatformContext(tx, subject, platformManagePermission)
	if err != nil {
		return uuid.Nil, err
	}
	var userID uuid.UUID
	err = scope.Transaction().QueryRowContext(ctx, `SELECT u.id
		FROM tenant_members m
		JOIN users u ON u.id = m.user_id
		JOIN platform_admins pa ON pa.user_id = u.id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND u.status = 'active'`,
		scope.TenantID(), scope.Subject().MemberID()).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, denied
	}
	if err != nil {
		return uuid.Nil, err
	}
	return userID, nil
}

// GrantPlatformAdmin is a trusted operator command; it is not reachable via the application API.
func (s *Store) GrantPlatformAdmin(ctx context.Context, tenantID, memberID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		return err
	}
	var userID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT m.user_id::text
		FROM tenant_members m
		LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active')`,
		tenantID, memberID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_member_not_found", "租户成员不存在")
	}
	if err != nil {
		return err
	}
	if !userID.Valid || userID.String == "" {
		return conflict("member_user_required", "该成员未绑定活跃用户账号，无法授予平台管理员权限")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO platform_admins (user_id) VALUES ($1::uuid) ON CONFLICT DO NOTHING`, userID.String); err != nil {
		return err
	}
	return tx.Commit()
}

func seedBuiltinHolidayCalendars(ctx context.Context, tx *sql.Tx) error {
	entries, err := fs.ReadDir(builtinHolidayCalendars, "builtin_holidays")
	if err != nil {
		return fmt.Errorf("read embedded holiday calendars: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, err := builtinHolidayCalendars.ReadFile("builtin_holidays/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read embedded holiday file %s: %w", entry.Name(), err)
		}
		var doc builtinHolidayCalendarFile
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse embedded holiday file %s: %w", entry.Name(), err)
		}
		region, year, days, err := normalizeHolidayCalendarInput(doc.Region, doc.Year, ReplaceHolidayCalendarInput{Days: doc.Days})
		if err != nil {
			return fmt.Errorf("validate embedded holiday file %s: %w", entry.Name(), err)
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO platform_holiday_calendars (region, year, revision)
			VALUES ($1, $2, 1) ON CONFLICT (region, year) DO NOTHING`, region, year)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			continue
		}
		for _, day := range days {
			if _, err := tx.ExecContext(ctx, `INSERT INTO platform_holiday_calendar_days (region, year, holiday_date, working, name)
				VALUES ($1, $2, $3::date, $4, $5)`, region, year, day.Date, day.Working, day.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadRegionalHolidayLookup(ctx context.Context, tx *sql.Tx, region string) (*regionalHolidayLookup, error) {
	if region == "" {
		return nil, nil
	}
	lookup := &regionalHolidayLookup{
		years: make(map[int]bool),
		days:  make(map[int64]regionalHolidayEntry),
	}
	yearRows, err := tx.QueryContext(ctx, `SELECT year FROM platform_holiday_calendars WHERE region = $1`, region)
	if err != nil {
		return nil, err
	}
	defer yearRows.Close()
	for yearRows.Next() {
		var year int
		if err := yearRows.Scan(&year); err != nil {
			return nil, err
		}
		lookup.years[year] = true
	}
	if err := yearRows.Err(); err != nil {
		return nil, err
	}
	if len(lookup.years) == 0 {
		return lookup, nil
	}
	dayRows, err := tx.QueryContext(ctx, `SELECT to_char(holiday_date, 'YYYY-MM-DD'), working, name
		FROM platform_holiday_calendar_days WHERE region = $1`, region)
	if err != nil {
		return nil, err
	}
	defer dayRows.Close()
	for dayRows.Next() {
		var dateText, name string
		var working bool
		if err := dayRows.Scan(&dateText, &working, &name); err != nil {
			return nil, err
		}
		parsed, err := time.Parse(time.DateOnly, dateText)
		if err != nil {
			return nil, err
		}
		lookup.days[workCalendarDayNumber(parsed)] = regionalHolidayEntry{working: working, name: name}
	}
	if err := dayRows.Err(); err != nil {
		return nil, err
	}
	return lookup, nil
}

func (s *Store) ListHolidayCalendars(ctx context.Context, actor Principal) ([]HolidayCalendarSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.region, c.year, c.revision, c.updated_at,
		(SELECT count(*) FROM platform_holiday_calendar_days d WHERE (d.region, d.year) = (c.region, c.year))
		FROM platform_holiday_calendars c
		ORDER BY c.region, c.year`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []HolidayCalendarSummary{}
	for rows.Next() {
		var item HolidayCalendarSummary
		if err := rows.Scan(&item.Region, &item.Year, &item.Revision, &item.UpdatedAt, &item.DayCount); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, tx.Commit()
}

func (s *Store) HolidayCalendar(ctx context.Context, actor Principal, region string, year int) (HolidayCalendar, error) {
	region = strings.TrimSpace(region)
	if !validHolidayRegion(region) {
		return HolidayCalendar{}, invalid("invalid_holiday_region", "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < minHolidayCalendarYear || year > maxHolidayCalendarYear {
		return HolidayCalendar{}, invalid("invalid_holiday_year", "节假日年份须在 1970 至 2100 之间")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return HolidayCalendar{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return HolidayCalendar{}, err
	}
	calendar, err := loadHolidayCalendarTx(ctx, tx, region, year)
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, tx.Commit()
}

func loadHolidayCalendarTx(ctx context.Context, tx *sql.Tx, region string, year int) (HolidayCalendar, error) {
	calendar := HolidayCalendar{Region: region, Year: year, Days: []HolidayCalendarDay{}}
	err := tx.QueryRowContext(ctx, `SELECT revision, updated_at FROM platform_holiday_calendars
		WHERE region = $1 AND year = $2`, region, year).Scan(&calendar.Revision, &calendar.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return HolidayCalendar{}, missing("holiday_calendar_not_found", "未找到对应地区和年份的节假日日历")
	}
	if err != nil {
		return HolidayCalendar{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT to_char(holiday_date, 'YYYY-MM-DD'), working, name
		FROM platform_holiday_calendar_days
		WHERE region = $1 AND year = $2
		ORDER BY holiday_date`, region, year)
	if err != nil {
		return HolidayCalendar{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var day HolidayCalendarDay
		if err := rows.Scan(&day.Date, &day.Working, &day.Name); err != nil {
			return HolidayCalendar{}, err
		}
		calendar.Days = append(calendar.Days, day)
	}
	if err := rows.Err(); err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, nil
}

func (s *Store) ReplaceHolidayCalendar(ctx context.Context, actor Principal, region string, year int, input ReplaceHolidayCalendarInput) (HolidayCalendar, error) {
	region, year, days, err := normalizeHolidayCalendarInput(region, year, input)
	if err != nil {
		return HolidayCalendar{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return HolidayCalendar{}, err
	}
	defer tx.Rollback()
	userID, err := requirePlatformAdmin(ctx, tx, actor)
	if err != nil {
		return HolidayCalendar{}, err
	}
	calendar, err := upsertHolidayCalendarTx(ctx, tx, region, year, days, &userID)
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, tx.Commit()
}

// OperatorImportHolidayCalendar is a trusted operator command; it is not reachable via the application API.
func (s *Store) OperatorImportHolidayCalendar(ctx context.Context, region string, year int, input ReplaceHolidayCalendarInput) (HolidayCalendar, error) {
	region, year, days, err := normalizeHolidayCalendarInput(region, year, input)
	if err != nil {
		return HolidayCalendar{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return HolidayCalendar{}, err
	}
	defer tx.Rollback()
	calendar, err := upsertHolidayCalendarTx(ctx, tx, region, year, days, nil)
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, tx.Commit()
}

func upsertHolidayCalendarTx(ctx context.Context, tx *sql.Tx, region string, year int, days []HolidayCalendarDay, updatedBy *uuid.UUID) (HolidayCalendar, error) {
	var updatedByArg any
	if updatedBy != nil {
		updatedByArg = updatedBy.String()
	}
	var revision int64
	var updatedAt time.Time
	err := tx.QueryRowContext(ctx, `INSERT INTO platform_holiday_calendars (region, year, revision, updated_at, updated_by_user_id)
		VALUES ($1, $2, 1, statement_timestamp(), $3::uuid)
		ON CONFLICT (region, year) DO UPDATE
		SET revision = platform_holiday_calendars.revision + 1,
		    updated_at = statement_timestamp(),
		    updated_by_user_id = EXCLUDED.updated_by_user_id
		RETURNING revision, updated_at`, region, year, updatedByArg).Scan(&revision, &updatedAt)
	if err != nil {
		return HolidayCalendar{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM platform_holiday_calendar_days WHERE region = $1 AND year = $2`, region, year); err != nil {
		return HolidayCalendar{}, err
	}
	for _, day := range days {
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_holiday_calendar_days (region, year, holiday_date, working, name)
			VALUES ($1, $2, $3::date, $4, $5)`, region, year, day.Date, day.Working, day.Name); err != nil {
			return HolidayCalendar{}, err
		}
	}
	return HolidayCalendar{
		Region:    region,
		Year:      year,
		Revision:  revision,
		UpdatedAt: updatedAt,
		Days:      days,
	}, nil
}

func (s *Store) DeleteHolidayCalendar(ctx context.Context, actor Principal, region string, year int) error {
	region = strings.TrimSpace(region)
	if !validHolidayRegion(region) {
		return invalid("invalid_holiday_region", "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < minHolidayCalendarYear || year > maxHolidayCalendarYear {
		return invalid("invalid_holiday_year", "节假日年份须在 1970 至 2100 之间")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := requirePlatformAdmin(ctx, tx, actor); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM platform_holiday_calendars WHERE region = $1 AND year = $2`, region, year)
	if err != nil {
		return err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if deleted == 0 {
		return missing("holiday_calendar_not_found", "未找到对应地区和年份的节假日日历")
	}
	return tx.Commit()
}
