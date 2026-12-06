package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// RegionalHolidayEntry describes one day's regional holiday override.
type RegionalHolidayEntry struct {
	Working bool
	Name    string
}

// RegionalHolidayLookup holds regional holiday years and day overrides loaded
// within the caller's active transaction snapshot.
type RegionalHolidayLookup struct {
	Years map[int]bool
	Days  map[int64]RegionalHolidayEntry
}

func (lookup *RegionalHolidayLookup) find(dayNumber int64) (RegionalHolidayEntry, bool) {
	if lookup == nil {
		return RegionalHolidayEntry{}, false
	}
	entry, ok := lookup.Days[dayNumber]
	return entry, ok
}

// RegionalHolidayReader loads regional holiday overrides using the caller's
// active transaction and snapshot (M3 contract).
type RegionalHolidayReader func(ctx context.Context, tx *sql.Tx, region string) (*RegionalHolidayLookup, error)

// WithRegionalHolidays injects the planning domain's transactional regional
// holiday lookup into Store.
func WithRegionalHolidays(reader RegionalHolidayReader) StoreOption {
	return func(store *Store) { store.regionalHolidays = reader }
}

func loadRegionalHolidayLookup(ctx context.Context, tx *sql.Tx, reader RegionalHolidayReader, region string) (*RegionalHolidayLookup, error) {
	if region == "" {
		return nil, nil
	}
	if reader == nil {
		return nil, errors.New("regional holiday reader is not configured on store")
	}
	return reader(ctx, tx, region)
}

type TenantWorkCalendar struct {
	Revision                  int64                  `json:"revision"`
	WorkingWeekdays           []int                  `json:"workingWeekdays"`
	HolidayRegion             string                 `json:"holidayRegion,omitempty"`
	Rules                     []WorkCalendarRule     `json:"rules"`
	StandardDailyMinutes      int                    `json:"standardDailyMinutes"`
	DailyWorkTimeLimitMinutes *int                   `json:"dailyWorkTimeLimitMinutes,omitempty"`
	CanEdit                   bool                   `json:"canEdit"`
	holidays                  *RegionalHolidayLookup `json:"-"`
}

type WorkCalendarRule struct {
	Date            string `json:"date"`
	Working         bool   `json:"working"`
	RepeatEveryDays int    `json:"repeatEveryDays,omitempty"`
	UntilDate       string `json:"untilDate,omitempty"`
}

const defaultTenantStandardDailyMinutes = 480

func defaultTenantWorkCalendar() TenantWorkCalendar {
	return TenantWorkCalendar{
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules:                []WorkCalendarRule{},
		StandardDailyMinutes: defaultTenantStandardDailyMinutes,
	}
}

func (s *Store) loadTenantWorkCalendar(ctx context.Context, tx *sql.Tx, tenantID string) (TenantWorkCalendar, error) {
	return loadTenantWorkCalendarWithHolidays(ctx, tx, s.regionalHolidays, tenantID)
}

func loadTenantWorkCalendarWithHolidays(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, tenantID string) (TenantWorkCalendar, error) {
	var calendar TenantWorkCalendar
	var settings []byte
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT revision, settings FROM tenant_work_calendar_revisions
		WHERE tenant_id = $1 ORDER BY revision DESC LIMIT 1`, tenantID).Scan(&revision, &settings)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultTenantWorkCalendar(), nil
	}
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	if err := json.Unmarshal(settings, &calendar); err != nil {
		return TenantWorkCalendar{}, err
	}
	if calendar.StandardDailyMinutes == 0 {
		calendar.StandardDailyMinutes = defaultTenantStandardDailyMinutes
	}
	calendar.Revision = revision
	if calendar.HolidayRegion != "" {
		calendar.holidays, err = loadRegionalHolidayLookup(ctx, tx, holidays, calendar.HolidayRegion)
		if err != nil {
			return TenantWorkCalendar{}, err
		}
	}
	return calendar, nil
}

type workCalendarEvaluator struct {
	weekdays [8]bool
	rules    []evaluatedWorkCalendarRule
	holidays *RegionalHolidayLookup
}

type evaluatedWorkCalendarRule struct {
	start, end int64
	repeat     int64
	bounded    bool
	working    bool
}

func newWorkCalendarEvaluator(calendar TenantWorkCalendar) workCalendarEvaluator {
	evaluate := workCalendarEvaluator{
		rules:    make([]evaluatedWorkCalendarRule, 0, len(calendar.Rules)),
		holidays: calendar.holidays,
	}
	for _, day := range calendar.WorkingWeekdays {
		evaluate.weekdays[day] = true
	}
	for _, rule := range calendar.Rules {
		start, _ := time.Parse(time.DateOnly, rule.Date)
		end, _ := time.Parse(time.DateOnly, rule.UntilDate)
		evaluate.rules = append(evaluate.rules, evaluatedWorkCalendarRule{
			start: workCalendarDayNumber(start), end: workCalendarDayNumber(end),
			repeat: int64(rule.RepeatEveryDays), bounded: rule.UntilDate != "", working: rule.Working,
		})
	}
	return evaluate
}

func (calendar workCalendarEvaluator) evaluateDay(day time.Time) (bool, string, string) {
	number := workCalendarDayNumber(day)
	for _, rule := range calendar.rules {
		delta := number - rule.start
		if delta < 0 || (rule.bounded && number > rule.end) {
			continue
		}
		if delta == 0 || (rule.repeat > 0 && delta%rule.repeat == 0) {
			return rule.working, "rule", ""
		}
	}
	if entry, ok := calendar.holidays.find(number); ok {
		return entry.Working, "holiday", entry.Name
	}
	return calendar.weekdays[(int(day.Weekday())+6)%7+1], "weekday", ""
}

func (calendar workCalendarEvaluator) isWorking(day time.Time) bool {
	working, _, _ := calendar.evaluateDay(day)
	return working
}

func workCalendarDayNumber(day time.Time) int64 {
	year, month, date := day.Date()
	return time.Date(year, month, date, 0, 0, 0, 0, time.UTC).Unix() / 86400
}
