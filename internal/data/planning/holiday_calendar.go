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
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

//go:embed builtin_holidays/*.json
var builtinHolidayCalendars embed.FS

const holidayRegionLockNamespace = 20261214

// The caller holds the tenant directory lock, so the configured region is stable.
// Read the holidays in a new statement after any wait for a writer to commit.
func lockScheduleHolidayRegion(ctx context.Context, tx *sql.Tx, tenantID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared($2::integer, hashtext(region))
		FROM (SELECT settings->>'holidayRegion' AS region FROM tenant_work_calendar_revisions
			WHERE tenant_id = $1 ORDER BY revision DESC LIMIT 1) AS current_calendar
		WHERE region <> ''`, tenantID, holidayRegionLockNamespace)
	return err
}

func lockHolidayRegionForWrite(ctx context.Context, tx *sql.Tx, region string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($2::integer, hashtext($1))`, region, holidayRegionLockNamespace)
	return err
}

type builtinHolidayCalendarFile struct {
	Region string                           `json:"region"`
	Year   int                              `json:"year"`
	Days   []planningbiz.HolidayCalendarDay `json:"days"`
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
		region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(doc.Region, doc.Year, planningbiz.ReplaceHolidayCalendarInput{Days: doc.Days})
		if err != nil {
			return fmt.Errorf("validate embedded holiday file %s: %w", entry.Name(), err)
		}
		if err := lockHolidayRegionForWrite(ctx, tx, region); err != nil {
			return err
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
func LoadRegionalHolidayLookupTx(ctx context.Context, tx *sql.Tx, region string) (*planningbiz.RegionalHolidayLookup, error) {
	if region == "" {
		return nil, nil
	}
	if tx == nil {
		return nil, platformdb.ErrNilTransaction
	}
	lookup := &planningbiz.RegionalHolidayLookup{
		Years: make(map[int]bool),
		Days:  make(map[int64]planningbiz.RegionalHolidayEntry),
	}
	// One statement keeps years and days on the same READ COMMITTED snapshot.
	// A year with no overrides still counts as present.
	rows, err := tx.QueryContext(ctx, `SELECT c.year, d.holiday_date, d.working, d.name
		FROM platform_holiday_calendars c
		LEFT JOIN platform_holiday_calendar_days d USING (region, year)
		WHERE c.region = $1`, region)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var year int
		var date sql.NullTime
		var working sql.NullBool
		var name sql.NullString
		if err := rows.Scan(&year, &date, &working, &name); err != nil {
			return nil, err
		}
		lookup.Years[year] = true
		if date.Valid {
			lookup.Days[planningbiz.WorkCalendarDayNumber(date.Time)] = planningbiz.RegionalHolidayEntry{Working: working.Bool, Name: name.String}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return lookup, nil
}

// HolidayCalendarService provides the planning domain operations for platform
// regional holiday calendar maintenance.
type HolidayCalendarService struct {
	authorize PlatformCalendarAuthorization
	tx        *platformdb.TxManager
}

// NewHolidayCalendarService constructs a HolidayCalendarService backed by tx.
func NewHolidayCalendarService(tx *platformdb.TxManager, authorize PlatformCalendarAuthorization) *HolidayCalendarService {
	return &HolidayCalendarService{tx: tx, authorize: authorize}
}

// ListHolidayCalendars returns all persisted regional holiday calendar summaries
// to an active tenant member.
func (s *HolidayCalendarService) ListHolidayCalendars(ctx context.Context, subject authz.Subject) ([]planningbiz.HolidayCalendarSummary, error) {
	var list []planningbiz.HolidayCalendarSummary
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
		list, err = platformdb.ScanRows(rows, func(r platformdb.RowScanner) (planningbiz.HolidayCalendarSummary, error) {
			var item planningbiz.HolidayCalendarSummary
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
func (s *HolidayCalendarService) HolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int) (planningbiz.HolidayCalendar, error) {
	region = strings.TrimSpace(region)
	if !planningbiz.ValidHolidayRegion(region) {
		return planningbiz.HolidayCalendar{}, errs.Invalid(errs.CodeInvalidHolidayRegion, "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < planningbiz.MinHolidayCalendarYear || year > planningbiz.MaxHolidayCalendarYear {
		return planningbiz.HolidayCalendar{}, errs.Invalid(errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间")
	}
	var calendar planningbiz.HolidayCalendar
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		var err error
		calendar, err = loadHolidayCalendarTx(ctx, tx, region, year)
		return err
	})
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	return calendar, nil
}

// PlatformCalendarAuthorization verifies a session and returns its audit identity.
type PlatformCalendarAuthorization func(context.Context, *sql.Tx, string) (uuid.UUID, error)

func WithPlatformCalendarAuthorization(authorize PlatformCalendarAuthorization) ServiceOption {
	return func(s *Service) { s.HolidayCalendarService.authorize = authorize }
}

func (s *HolidayCalendarService) requireAdmin(ctx context.Context, tx *sql.Tx, session planningbiz.CalendarSession) (uuid.UUID, error) {
	if s.authorize == nil || session.Token() == "" {
		return uuid.Nil, errs.Forbidden(errs.CodePlatformAdminRequired, "需要平台管理员权限")
	}
	return s.authorize(ctx, tx, session.Token())
}

// ReplaceHolidayCalendar atomically upserts the calendar head and replaces its
// days. Requires a live platform administrator account.
func (s *HolidayCalendarService) ReplaceHolidayCalendar(ctx context.Context, session planningbiz.CalendarSession, region string, year int, input planningbiz.ReplaceHolidayCalendarInput) (planningbiz.HolidayCalendar, error) {
	region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(region, year, input)
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	var calendar planningbiz.HolidayCalendar
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		userID, err := s.requireAdmin(ctx, tx, session)
		if err != nil {
			return err
		}
		calendar, err = upsertHolidayCalendarTx(ctx, tx, region, year, days, &userID)
		return err
	})
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	return calendar, nil
}

// OperatorImportHolidayCalendar is the trusted CLI operator import command.
// It is not reachable via the application HTTP API.
func (s *HolidayCalendarService) OperatorImportHolidayCalendar(ctx context.Context, region string, year int, input planningbiz.ReplaceHolidayCalendarInput) (planningbiz.HolidayCalendar, error) {
	region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(region, year, input)
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	var calendar planningbiz.HolidayCalendar
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var err error
		calendar, err = upsertHolidayCalendarTx(ctx, tx, region, year, days, nil)
		return err
	})
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	return calendar, nil
}

// DeleteHolidayCalendar deletes one regional holiday calendar year (cascading
// its day entries). Requires a live platform administrator account.
func (s *HolidayCalendarService) DeleteHolidayCalendar(ctx context.Context, session planningbiz.CalendarSession, region string, year int) error {
	region = strings.TrimSpace(region)
	if !planningbiz.ValidHolidayRegion(region) {
		return errs.Invalid(errs.CodeInvalidHolidayRegion, "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < planningbiz.MinHolidayCalendarYear || year > planningbiz.MaxHolidayCalendarYear {
		return errs.Invalid(errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := s.requireAdmin(ctx, tx, session); err != nil {
			return err
		}
		if err := lockHolidayRegionForWrite(ctx, tx, region); err != nil {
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

func loadHolidayCalendarTx(ctx context.Context, tx *sql.Tx, region string, year int) (planningbiz.HolidayCalendar, error) {
	calendar := planningbiz.HolidayCalendar{Region: region, Year: year, Days: []planningbiz.HolidayCalendarDay{}}
	err := tx.QueryRowContext(ctx, `SELECT revision, updated_at FROM platform_holiday_calendars
		WHERE region = $1 AND year = $2`, region, year).Scan(&calendar.Revision, &calendar.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return planningbiz.HolidayCalendar{}, errs.NotFound(errs.CodeHolidayCalendarNotFound, "未找到对应地区和年份的节假日日历")
	}
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT to_char(holiday_date, 'YYYY-MM-DD'), working, name
		FROM platform_holiday_calendar_days
		WHERE region = $1 AND year = $2
		ORDER BY holiday_date`, region, year)
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	calendar.Days, err = platformdb.ScanRows(rows, func(r platformdb.RowScanner) (planningbiz.HolidayCalendarDay, error) {
		var day planningbiz.HolidayCalendarDay
		return day, r.Scan(&day.Date, &day.Working, &day.Name)
	})
	if err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	return calendar, nil
}

func upsertHolidayCalendarTx(ctx context.Context, tx *sql.Tx, region string, year int, days []planningbiz.HolidayCalendarDay, updatedBy *uuid.UUID) (planningbiz.HolidayCalendar, error) {
	if err := lockHolidayRegionForWrite(ctx, tx, region); err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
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
		return planningbiz.HolidayCalendar{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM platform_holiday_calendar_days WHERE region = $1 AND year = $2`, region, year); err != nil {
		return planningbiz.HolidayCalendar{}, err
	}
	for _, day := range days {
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_holiday_calendar_days (region, year, holiday_date, working, name)
			VALUES ($1, $2, $3::date, $4, $5)`, region, year, day.Date, day.Working, day.Name); err != nil {
			return planningbiz.HolidayCalendar{}, err
		}
	}
	return planningbiz.HolidayCalendar{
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
