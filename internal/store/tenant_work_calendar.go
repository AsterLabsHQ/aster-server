package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

var holidayRegionPattern = regexp.MustCompile(`^[A-Z]{2}(-[A-Z0-9]{1,10})?$`)

func validHolidayRegion(region string) bool {
	return holidayRegionPattern.MatchString(region)
}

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

func (lookup *RegionalHolidayLookup) hasYear(year int) bool {
	return lookup != nil && lookup.Years[year]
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

type WorkCalendarPreviewInput struct {
	StartDate string              `json:"startDate"`
	EndDate   string              `json:"endDate"`
	Calendar  *TenantWorkCalendar `json:"calendar,omitempty"`
}

type WorkCalendarDay struct {
	Date        string `json:"date"`
	Working     bool   `json:"working"`
	Source      string `json:"source"`
	HolidayName string `json:"holidayName,omitempty"`
}

type WorkCalendarPreview struct {
	Revision            int64             `json:"revision"`
	HolidayRegion       string            `json:"holidayRegion,omitempty"`
	HolidayDataMissing  bool              `json:"holidayDataMissing,omitempty"`
	MissingHolidayYears []int             `json:"missingHolidayYears,omitempty"`
	Days                []WorkCalendarDay `json:"days"`
}

const defaultTenantStandardDailyMinutes = 480

func defaultTenantWorkCalendar() TenantWorkCalendar {
	return TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []WorkCalendarRule{},
		StandardDailyMinutes: defaultTenantStandardDailyMinutes}
}

func normalizeTenantWorkCalendar(input TenantWorkCalendar) (TenantWorkCalendar, error) {
	if input.Revision < 0 || len(input.WorkingWeekdays) == 0 || len(input.WorkingWeekdays) > 7 || len(input.Rules) > 100 {
		return TenantWorkCalendar{}, invalid("invalid_work_calendar", "日历修订号须为非负整数，须设置 1 至 7 个工作日，规则最多 100 条")
	}
	if input.StandardDailyMinutes < 0 || input.StandardDailyMinutes > 1440 {
		return TenantWorkCalendar{}, invalid("invalid_work_calendar", "标准日工时须为 1 至 1440 分钟")
	}
	if limit := input.DailyWorkTimeLimitMinutes; limit != nil && (*limit < 0 || *limit > 1440) {
		return TenantWorkCalendar{}, invalid("invalid_work_calendar", "每日工时登记上限须为 0 至 1440 分钟，0 表示不限额")
	}
	input.HolidayRegion = strings.TrimSpace(input.HolidayRegion)
	if input.HolidayRegion != "" && !validHolidayRegion(input.HolidayRegion) {
		return TenantWorkCalendar{}, invalid("invalid_work_calendar", "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	input.WorkingWeekdays = slices.Clone(input.WorkingWeekdays)
	slices.Sort(input.WorkingWeekdays)
	for index, day := range input.WorkingWeekdays {
		if day < 1 || day > 7 || (index > 0 && day == input.WorkingWeekdays[index-1]) {
			return TenantWorkCalendar{}, invalid("invalid_work_calendar", "工作日须为 1 至 7 的不同数字，分别表示周一至周日")
		}
	}
	input.Rules = append([]WorkCalendarRule{}, input.Rules...)
	for _, rule := range input.Rules {
		if rule.Date == "" || !validScheduleDate(rule.Date) || rule.RepeatEveryDays < 0 || rule.RepeatEveryDays > 366 ||
			(rule.UntilDate != "" && (rule.RepeatEveryDays == 0 || !validScheduleDate(rule.UntilDate) || rule.UntilDate < rule.Date)) {
			return TenantWorkCalendar{}, invalid("invalid_work_calendar", "规则须填写有效日期。重复间隔须为 1 至 366 天，结束日期仅适用于重复规则且不得早于起始日期")
		}
	}
	return input, nil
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

func (s *Store) TenantWorkCalendar(ctx context.Context, actor Principal) (TenantWorkCalendar, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return TenantWorkCalendar{}, err
	}
	calendar, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	// Active membership was checked in this same repeatable-read snapshot.
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins
		WHERE tenant_id = $1 AND member_id = $2)`, actor.TenantID, actor.MemberID).Scan(&calendar.CanEdit); err != nil {
		return TenantWorkCalendar{}, err
	}
	return calendar, tx.Commit()
}

func (s *Store) UpdateTenantWorkCalendar(ctx context.Context, actor Principal, input TenantWorkCalendar) (TenantWorkCalendar, error) {
	if actor.IsApplication() {
		return TenantWorkCalendar{}, applicationOperationForbidden()
	}
	input, err := normalizeTenantWorkCalendar(input)
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	// Re-read the head after acquiring the tenant lock, including after waiting
	// for a concurrent publisher under a customized PostgreSQL default.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	defer tx.Rollback()
	// Serialize the first publish as well as subsequent publishes. Scheduling commands
	// take the shared tenant lock before their project locks.
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return TenantWorkCalendar{}, err
	}
	if err := requireTenantManagement(ctx, tx, actor); err != nil {
		return TenantWorkCalendar{}, err
	}
	current, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	if current.Revision != input.Revision {
		return TenantWorkCalendar{}, conflict("stale_work_calendar_revision", "组织工作日历已更新，请重新加载后再发布")
	}
	if input.StandardDailyMinutes == 0 {
		input.StandardDailyMinutes = current.StandardDailyMinutes
	}
	limitChanged := false
	switch limit := input.DailyWorkTimeLimitMinutes; {
	case limit == nil:
		input.DailyWorkTimeLimitMinutes = current.DailyWorkTimeLimitMinutes
	case *limit == 0:
		input.DailyWorkTimeLimitMinutes = nil
		limitChanged = current.DailyWorkTimeLimitMinutes != nil
	default:
		limitChanged = current.DailyWorkTimeLimitMinutes == nil || *current.DailyWorkTimeLimitMinutes != *limit
	}
	if !limitChanged && current.StandardDailyMinutes == input.StandardDailyMinutes &&
		current.HolidayRegion == input.HolidayRegion &&
		slices.Equal(current.WorkingWeekdays, input.WorkingWeekdays) && slices.Equal(current.Rules, input.Rules) {
		current.CanEdit = true
		return current, tx.Commit()
	}
	input.Revision++
	settings, err := json.Marshal(struct {
		WorkingWeekdays           []int              `json:"workingWeekdays"`
		HolidayRegion             string             `json:"holidayRegion,omitempty"`
		Rules                     []WorkCalendarRule `json:"rules"`
		StandardDailyMinutes      int                `json:"standardDailyMinutes"`
		DailyWorkTimeLimitMinutes *int               `json:"dailyWorkTimeLimitMinutes,omitempty"`
	}{WorkingWeekdays: input.WorkingWeekdays, HolidayRegion: input.HolidayRegion, Rules: input.Rules, StandardDailyMinutes: input.StandardDailyMinutes,
		DailyWorkTimeLimitMinutes: input.DailyWorkTimeLimitMinutes})
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_work_calendar_revisions
		(tenant_id, revision, settings, actor_member_id, request_id)
		VALUES ($1, $2, $3, $4, $5)`, actor.TenantID, input.Revision, string(settings), actor.MemberID, actor.RequestID); err != nil {
		return TenantWorkCalendar{}, err
	}
	input.CanEdit = true
	return input, tx.Commit()
}

func (s *Store) PreviewTenantWorkCalendar(ctx context.Context, actor Principal, input WorkCalendarPreviewInput) (WorkCalendarPreview, error) {
	start, end, count, err := workCalendarPreviewRange(input.StartDate, input.EndDate)
	if err != nil {
		return WorkCalendarPreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WorkCalendarPreview{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return WorkCalendarPreview{}, err
	}
	calendar, err := s.loadTenantWorkCalendar(ctx, tx, actor.TenantID)
	if err != nil {
		return WorkCalendarPreview{}, err
	}
	preview := WorkCalendarPreview{Revision: calendar.Revision, Days: make([]WorkCalendarDay, 0, count)}
	if input.Calendar != nil {
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return WorkCalendarPreview{}, err
		}
		calendar, err = normalizeTenantWorkCalendar(*input.Calendar)
		if err != nil {
			return WorkCalendarPreview{}, err
		}
		if calendar.HolidayRegion != "" {
			calendar.holidays, err = loadRegionalHolidayLookup(ctx, tx, s.regionalHolidays, calendar.HolidayRegion)
			if err != nil {
				return WorkCalendarPreview{}, err
			}
		}
	}
	preview.HolidayRegion = calendar.HolidayRegion
	if calendar.HolidayRegion != "" {
		for year := start.Year(); year <= end.Year(); year++ {
			if !calendar.holidays.hasYear(year) {
				preview.HolidayDataMissing = true
				preview.MissingHolidayYears = append(preview.MissingHolidayYears, year)
			}
		}
	}
	evaluate := newWorkCalendarEvaluator(calendar)
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		working, source, holidayName := evaluate.evaluateDay(day)
		preview.Days = append(preview.Days, WorkCalendarDay{
			Date:        day.Format(time.DateOnly),
			Working:     working,
			Source:      source,
			HolidayName: holidayName,
		})
	}
	return preview, tx.Commit()
}

func workCalendarPreviewRange(first, last string) (time.Time, time.Time, int, error) {
	if first != "" && last != "" && validScheduleDate(first) && validScheduleDate(last) {
		start, _ := time.Parse(time.DateOnly, first)
		end, _ := time.Parse(time.DateOnly, last)
		count := workCalendarDayNumber(end) - workCalendarDayNumber(start) + 1
		if count >= 1 && count <= 366 {
			return start, end, int(count), nil
		}
	}
	return time.Time{}, time.Time{}, 0, invalid("invalid_work_calendar_range", "预览日期须按先后顺序填写，且范围为 1 至 366 天")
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
