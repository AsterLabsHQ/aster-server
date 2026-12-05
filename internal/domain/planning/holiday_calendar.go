// Package planning owns the planning bounded context, starting with regional
// holiday calendar maintenance and transaction-scoped lookups/seeding.
package planning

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
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

//go:embed builtin_holidays/*.json
var builtinHolidayCalendars embed.FS

var holidayRegionPattern = regexp.MustCompile(`^[A-Z]{2}(-[A-Z0-9]{1,10})?$`)

const (
	minHolidayCalendarYear   = 1970
	maxHolidayCalendarYear   = 2100
	maxHolidayCalendarDays   = 366
	maxHolidayNameRunes      = 120
	platformManagePermission = "platform.manage"
)

// HolidayCalendarDay represents a single holiday or compensatory workday entry.
type HolidayCalendarDay struct {
	Date    string `json:"date"`
	Working bool   `json:"working"`
	Name    string `json:"name"`
}

// HolidayCalendarSummary summarizes a persisted regional holiday calendar year.
type HolidayCalendarSummary struct {
	Region    string    `json:"region"`
	Year      int       `json:"year"`
	Revision  int64     `json:"revision"`
	DayCount  int       `json:"dayCount"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// HolidayCalendar holds the full definition of one regional holiday calendar year.
type HolidayCalendar struct {
	Region    string               `json:"region"`
	Year      int                  `json:"year"`
	Revision  int64                `json:"revision"`
	UpdatedAt time.Time            `json:"updatedAt"`
	Days      []HolidayCalendarDay `json:"days"`
}

// ReplaceHolidayCalendarInput replaces all holiday entries for one (region, year).
type ReplaceHolidayCalendarInput struct {
	Days []HolidayCalendarDay `json:"days"`
}

type builtinHolidayCalendarFile struct {
	Region string               `json:"region"`
	Year   int                  `json:"year"`
	Days   []HolidayCalendarDay `json:"days"`
}

// RegionalHolidayEntry stores one day's override in a RegionalHolidayLookup.
type RegionalHolidayEntry struct {
	Working bool
	Name    string
}

// RegionalHolidayLookup is an immutable transaction-snapshot lookup of all
// loaded holiday years and day overrides for a region.
type RegionalHolidayLookup struct {
	Years map[int]bool
	Days  map[int64]RegionalHolidayEntry
}

// HasYear reports whether regional holiday data exists for year.
func (lookup *RegionalHolidayLookup) HasYear(year int) bool {
	return lookup != nil && lookup.Years[year]
}

// Find returns the holiday override for dayNumber if one exists.
func (lookup *RegionalHolidayLookup) Find(dayNumber int64) (RegionalHolidayEntry, bool) {
	if lookup == nil {
		return RegionalHolidayEntry{}, false
	}
	entry, ok := lookup.Days[dayNumber]
	return entry, ok
}

// ValidHolidayRegion reports whether region matches the uppercase region code format.
func ValidHolidayRegion(region string) bool {
	return holidayRegionPattern.MatchString(region)
}

// WorkCalendarDayNumber converts a calendar date into a UTC day index.
func WorkCalendarDayNumber(day time.Time) int64 {
	year, month, date := day.Date()
	return time.Date(year, month, date, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func validCalendarDate(value string) bool {
	if value == "" {
		return false
	}
	parsed, err := time.Parse(time.DateOnly, value)
	return err == nil && parsed.Year() > 0 && parsed.Format(time.DateOnly) == value
}

// NormalizeHolidayCalendarInput trims, validates, deduplicates, and sorts a holiday calendar payload.
func NormalizeHolidayCalendarInput(region string, year int, input ReplaceHolidayCalendarInput) (string, int, []HolidayCalendarDay, error) {
	region = strings.TrimSpace(region)
	if !ValidHolidayRegion(region) {
		return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayRegion, "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < minHolidayCalendarYear || year > maxHolidayCalendarYear {
		return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间")
	}
	if len(input.Days) > maxHolidayCalendarDays {
		return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "单年节假日条目最多 366 条")
	}
	seen := make(map[string]struct{}, len(input.Days))
	days := make([]HolidayCalendarDay, 0, len(input.Days))
	for _, day := range input.Days {
		dateText := strings.TrimSpace(day.Date)
		if !validCalendarDate(dateText) {
			return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "节假日日期须为有效的 YYYY-MM-DD 格式")
		}
		parsed, _ := time.Parse(time.DateOnly, dateText)
		if parsed.Year() != year {
			return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "节假日日期须全部落在指定年份内")
		}
		if _, dup := seen[dateText]; dup {
			return "", 0, nil, errs.Invalid(errs.CodeDuplicateHolidayDate, "同一年份内不能包含重复的节假日日期")
		}
		seen[dateText] = struct{}{}
		name := strings.TrimSpace(day.Name)
		if name == "" || utf8.RuneCountInString(name) > maxHolidayNameRunes {
			return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "节假日名称不能为空且不超过 120 个字符")
		}
		days = append(days, HolidayCalendarDay{Date: dateText, Working: day.Working, Name: name})
	}
	slices.SortFunc(days, func(left, right HolidayCalendarDay) int {
		return strings.Compare(left.Date, right.Date)
	})
	return region, year, days, nil
}

// SeedBuiltinHolidayCalendars seeds embedded regional holiday calendars within
// the caller's migration transaction (M3 contract). Existing (region, year)
// calendars are skipped idempotently without modifying their revision or days.
func SeedBuiltinHolidayCalendars(ctx context.Context, tx *sql.Tx) error {
	if tx == nil {
		return platformdb.ErrNilTransaction
	}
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
		region, year, days, err := NormalizeHolidayCalendarInput(doc.Region, doc.Year, ReplaceHolidayCalendarInput{Days: doc.Days})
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

// LoadRegionalHolidayLookupTx reads all persisted holiday years and days for
// region within the caller's transaction and snapshot (M3 contract).
func LoadRegionalHolidayLookupTx(ctx context.Context, tx *sql.Tx, region string) (*RegionalHolidayLookup, error) {
	if region == "" {
		return nil, nil
	}
	if tx == nil {
		return nil, platformdb.ErrNilTransaction
	}
	lookup := &RegionalHolidayLookup{
		Years: make(map[int]bool),
		Days:  make(map[int64]RegionalHolidayEntry),
	}
	yearRows, err := tx.QueryContext(ctx, `SELECT year FROM platform_holiday_calendars WHERE region = $1`, region)
	if err != nil {
		return nil, err
	}
	years, err := platformdb.ScanRows(yearRows, func(r platformdb.RowScanner) (int, error) {
		var year int
		return year, r.Scan(&year)
	})
	if err != nil {
		return nil, err
	}
	for _, year := range years {
		lookup.Years[year] = true
	}
	if len(lookup.Years) == 0 {
		return lookup, nil
	}
	dayRows, err := tx.QueryContext(ctx, `SELECT to_char(holiday_date, 'YYYY-MM-DD'), working, name
		FROM platform_holiday_calendar_days WHERE region = $1`, region)
	if err != nil {
		return nil, err
	}
	type rawDay struct {
		dateText string
		working  bool
		name     string
	}
	days, err := platformdb.ScanRows(dayRows, func(r platformdb.RowScanner) (rawDay, error) {
		var item rawDay
		return item, r.Scan(&item.dateText, &item.working, &item.name)
	})
	if err != nil {
		return nil, err
	}
	for _, item := range days {
		parsed, err := time.Parse(time.DateOnly, item.dateText)
		if err != nil {
			return nil, err
		}
		lookup.Days[WorkCalendarDayNumber(parsed)] = RegionalHolidayEntry{Working: item.working, Name: item.name}
	}
	return lookup, nil
}

// HolidayCalendarService provides the planning domain operations for platform
// regional holiday calendar maintenance.
type HolidayCalendarService struct {
	tx *platformdb.TxManager
}

// NewHolidayCalendarService constructs a HolidayCalendarService backed by tx.
func NewHolidayCalendarService(tx *platformdb.TxManager) *HolidayCalendarService {
	return &HolidayCalendarService{tx: tx}
}

// ListHolidayCalendars returns all persisted regional holiday calendar summaries
// to an active tenant member.
func (s *HolidayCalendarService) ListHolidayCalendars(ctx context.Context, subject authz.Subject) ([]HolidayCalendarSummary, error) {
	var list []HolidayCalendarSummary
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.region, c.year, c.revision, c.updated_at,
			(SELECT count(*) FROM platform_holiday_calendar_days d WHERE (d.region, d.year) = (c.region, c.year))
			FROM platform_holiday_calendars c
			ORDER BY c.region, c.year`)
		if err != nil {
			return err
		}
		list, err = platformdb.ScanRows(rows, func(r platformdb.RowScanner) (HolidayCalendarSummary, error) {
			var item HolidayCalendarSummary
			return item, r.Scan(&item.Region, &item.Year, &item.Revision, &item.UpdatedAt, &item.DayCount)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

// HolidayCalendar returns a single regional holiday calendar year to an active
// tenant member.
func (s *HolidayCalendarService) HolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int) (HolidayCalendar, error) {
	region = strings.TrimSpace(region)
	if !ValidHolidayRegion(region) {
		return HolidayCalendar{}, errs.Invalid(errs.CodeInvalidHolidayRegion, "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < minHolidayCalendarYear || year > maxHolidayCalendarYear {
		return HolidayCalendar{}, errs.Invalid(errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间")
	}
	var calendar HolidayCalendar
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		var err error
		calendar, err = loadHolidayCalendarTx(ctx, tx, region, year)
		return err
	})
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, nil
}

// ReplaceHolidayCalendar atomically upserts the calendar head and replaces its
// days. Requires an active platform administrator member.
func (s *HolidayCalendarService) ReplaceHolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int, input ReplaceHolidayCalendarInput) (HolidayCalendar, error) {
	region, year, days, err := NormalizeHolidayCalendarInput(region, year, input)
	if err != nil {
		return HolidayCalendar{}, err
	}
	var calendar HolidayCalendar
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		userID, err := requirePlatformAdmin(ctx, tx, subject)
		if err != nil {
			return err
		}
		calendar, err = upsertHolidayCalendarTx(ctx, tx, region, year, days, &userID)
		return err
	})
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, nil
}

// OperatorImportHolidayCalendar is the trusted CLI operator import command.
// It is not reachable via the application HTTP API.
func (s *HolidayCalendarService) OperatorImportHolidayCalendar(ctx context.Context, region string, year int, input ReplaceHolidayCalendarInput) (HolidayCalendar, error) {
	region, year, days, err := NormalizeHolidayCalendarInput(region, year, input)
	if err != nil {
		return HolidayCalendar{}, err
	}
	var calendar HolidayCalendar
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var err error
		calendar, err = upsertHolidayCalendarTx(ctx, tx, region, year, days, nil)
		return err
	})
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, nil
}

// DeleteHolidayCalendar deletes one regional holiday calendar year (cascading
// its day entries). Requires an active platform administrator member.
func (s *HolidayCalendarService) DeleteHolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int) error {
	region = strings.TrimSpace(region)
	if !ValidHolidayRegion(region) {
		return errs.Invalid(errs.CodeInvalidHolidayRegion, "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < minHolidayCalendarYear || year > maxHolidayCalendarYear {
		return errs.Invalid(errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := requirePlatformAdmin(ctx, tx, subject); err != nil {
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
			return errs.NotFound(errs.CodeHolidayCalendarNotFound, "未找到对应地区和年份的节假日日历")
		}
		return nil
	})
}

func loadHolidayCalendarTx(ctx context.Context, tx *sql.Tx, region string, year int) (HolidayCalendar, error) {
	calendar := HolidayCalendar{Region: region, Year: year, Days: []HolidayCalendarDay{}}
	err := tx.QueryRowContext(ctx, `SELECT revision, updated_at FROM platform_holiday_calendars
		WHERE region = $1 AND year = $2`, region, year).Scan(&calendar.Revision, &calendar.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return HolidayCalendar{}, errs.NotFound(errs.CodeHolidayCalendarNotFound, "未找到对应地区和年份的节假日日历")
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
	calendar.Days, err = platformdb.ScanRows(rows, func(r platformdb.RowScanner) (HolidayCalendarDay, error) {
		var day HolidayCalendarDay
		return day, r.Scan(&day.Date, &day.Working, &day.Name)
	})
	if err != nil {
		return HolidayCalendar{}, err
	}
	return calendar, nil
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

func requireTenantMember(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() == authz.Installation || subject.Kind() == authz.Delegated {
		return errs.Forbidden(errs.CodeApplicationOperationDenied, "该操作仅限成员使用")
	}
	if subject.Kind() != authz.Member {
		return errs.Forbidden(errs.CodeTenantMembershipRequired, "需要组织成员权限")
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`,
		subject.TenantID(), subject.MemberID()).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return errs.Forbidden(errs.CodeTenantMembershipRequired, "需要组织成员权限")
	}
	return nil
}

func requirePlatformAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject) (uuid.UUID, error) {
	denied := errs.Forbidden(errs.CodePlatformAdminRequired, "需要平台管理员权限")
	if subject.Kind() != authz.Member {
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
