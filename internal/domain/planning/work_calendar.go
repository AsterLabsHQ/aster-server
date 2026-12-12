package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

const defaultTenantStandardDailyMinutes = 480

// TenantWorkCalendar holds the effective work calendar configuration for a tenant.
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

// WorkCalendarRule overrides working/non-working status for a date or recurring cadence.
type WorkCalendarRule struct {
	Date            string `json:"date"`
	Working         bool   `json:"working"`
	RepeatEveryDays int    `json:"repeatEveryDays,omitempty"`
	UntilDate       string `json:"untilDate,omitempty"`
}

// WorkCalendarPreviewInput requests day-by-day evaluation of the published or draft calendar.
type WorkCalendarPreviewInput struct {
	StartDate string              `json:"startDate"`
	EndDate   string              `json:"endDate"`
	Calendar  *TenantWorkCalendar `json:"calendar,omitempty"`
}

// WorkCalendarDay describes one evaluated calendar date in a preview range.
type WorkCalendarDay struct {
	Date        string `json:"date"`
	Working     bool   `json:"working"`
	Source      string `json:"source"`
	HolidayName string `json:"holidayName,omitempty"`
}

// WorkCalendarPreview summarizes evaluated calendar days and regional holiday coverage.
type WorkCalendarPreview struct {
	Revision            int64             `json:"revision"`
	HolidayRegion       string            `json:"holidayRegion,omitempty"`
	HolidayDataMissing  bool              `json:"holidayDataMissing,omitempty"`
	MissingHolidayYears []int             `json:"missingHolidayYears,omitempty"`
	Days                []WorkCalendarDay `json:"days"`
}

func defaultTenantWorkCalendar() TenantWorkCalendar {
	return TenantWorkCalendar{
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules:                []WorkCalendarRule{},
		StandardDailyMinutes: defaultTenantStandardDailyMinutes,
	}
}

// NormalizeTenantWorkCalendar validates and normalizes a tenant work calendar input.
func NormalizeTenantWorkCalendar(input TenantWorkCalendar) (TenantWorkCalendar, error) {
	if input.Revision < 0 || len(input.WorkingWeekdays) == 0 || len(input.WorkingWeekdays) > 7 || len(input.Rules) > 100 {
		return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "日历修订号须为非负整数，须设置 1 至 7 个工作日，规则最多 100 条")
	}
	if input.StandardDailyMinutes < 0 || input.StandardDailyMinutes > 1440 {
		return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "标准日工时须为 1 至 1440 分钟")
	}
	if limit := input.DailyWorkTimeLimitMinutes; limit != nil && (*limit < 0 || *limit > 1440) {
		return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "每日工时登记上限须为 0 至 1440 分钟，0 表示不限额")
	}
	input.HolidayRegion = strings.TrimSpace(input.HolidayRegion)
	if input.HolidayRegion != "" && !ValidHolidayRegion(input.HolidayRegion) {
		return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	input.WorkingWeekdays = slices.Clone(input.WorkingWeekdays)
	slices.Sort(input.WorkingWeekdays)
	for index, day := range input.WorkingWeekdays {
		if day < 1 || day > 7 || (index > 0 && day == input.WorkingWeekdays[index-1]) {
			return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "工作日须为 1 至 7 的不同数字，分别表示周一至周日")
		}
	}
	input.Rules = append([]WorkCalendarRule{}, input.Rules...)
	for _, rule := range input.Rules {
		if rule.Date == "" || !validScheduleDate(rule.Date) || rule.RepeatEveryDays < 0 || rule.RepeatEveryDays > 366 ||
			(rule.UntilDate != "" && (rule.RepeatEveryDays == 0 || !validScheduleDate(rule.UntilDate) || rule.UntilDate < rule.Date)) {
			return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "规则须填写有效日期。重复间隔须为 1 至 366 天，结束日期仅适用于重复规则且不得早于起始日期")
		}
	}
	return input, nil
}

func loadTenantWorkCalendarTx(ctx context.Context, tx *sql.Tx, tenantID string) (TenantWorkCalendar, error) {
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
		calendar.holidays, err = LoadRegionalHolidayLookupTx(ctx, tx, calendar.HolidayRegion)
		if err != nil {
			return TenantWorkCalendar{}, err
		}
	}
	return calendar, nil
}

// TenantWorkCalendar returns the tenant's active work calendar and edit permission flag.
func (s *Service) TenantWorkCalendar(ctx context.Context, subject authz.Subject) (TenantWorkCalendar, error) {
	var calendar TenantWorkCalendar
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		var err error
		calendar, err = loadTenantWorkCalendarTx(ctx, tx, subject.TenantID())
		if err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins
			WHERE tenant_id = $1 AND member_id = $2)`, subject.TenantID(), subject.MemberID()).Scan(&calendar.CanEdit)
	})
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	return calendar, nil
}

// UpdateTenantWorkCalendar publishes a new tenant work calendar revision under the tenant lock.
func (s *Service) UpdateTenantWorkCalendar(ctx context.Context, subject authz.Subject, requestID string, input TenantWorkCalendar) (TenantWorkCalendar, error) {
	if subject.Kind() == authz.Installation || subject.Kind() == authz.Delegated {
		return TenantWorkCalendar{}, errs.Forbidden(errs.CodeApplicationOperationDenied, "该操作仅限成员使用")
	}
	input, err := NormalizeTenantWorkCalendar(input)
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	var updated TenantWorkCalendar
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectoryTx(ctx, tx, subject.TenantID(), true); err != nil {
			return err
		}
		if err := requireTenantManagementTx(ctx, tx, subject); err != nil {
			return err
		}
		current, err := loadTenantWorkCalendarTx(ctx, tx, subject.TenantID())
		if err != nil {
			return err
		}
		if current.Revision != input.Revision {
			return errs.Conflict("stale_work_calendar_revision", "组织工作日历已更新，请重新加载后再发布")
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
			updated = current
			return nil
		}
		input.Revision++
		settings, err := json.Marshal(struct {
			WorkingWeekdays           []int              `json:"workingWeekdays"`
			HolidayRegion             string             `json:"holidayRegion,omitempty"`
			Rules                     []WorkCalendarRule `json:"rules"`
			StandardDailyMinutes      int                `json:"standardDailyMinutes"`
			DailyWorkTimeLimitMinutes *int               `json:"dailyWorkTimeLimitMinutes,omitempty"`
		}{
			WorkingWeekdays:           input.WorkingWeekdays,
			HolidayRegion:             input.HolidayRegion,
			Rules:                     input.Rules,
			StandardDailyMinutes:      input.StandardDailyMinutes,
			DailyWorkTimeLimitMinutes: input.DailyWorkTimeLimitMinutes,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_work_calendar_revisions
			(tenant_id, revision, settings, actor_member_id, request_id)
			VALUES ($1, $2, $3, $4, $5)`, subject.TenantID(), input.Revision, string(settings), subject.MemberID(), requestID); err != nil {
			return err
		}
		input.CanEdit = true
		updated = input
		return nil
	})
	if err != nil {
		return TenantWorkCalendar{}, err
	}
	return updated, nil
}

// PreviewTenantWorkCalendar evaluates calendar days across a bounded range for
// either the published tenant calendar or a tenant-admin draft override.
func (s *Service) PreviewTenantWorkCalendar(ctx context.Context, subject authz.Subject, input WorkCalendarPreviewInput) (WorkCalendarPreview, error) {
	start, end, count, err := workCalendarPreviewRange(input.StartDate, input.EndDate)
	if err != nil {
		return WorkCalendarPreview{}, err
	}
	var preview WorkCalendarPreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		calendar, err := loadTenantWorkCalendarTx(ctx, tx, subject.TenantID())
		if err != nil {
			return err
		}
		preview = WorkCalendarPreview{Revision: calendar.Revision, Days: make([]WorkCalendarDay, 0, count)}
		if input.Calendar != nil {
			if err := requireTenantManagementTx(ctx, tx, subject); err != nil {
				return err
			}
			calendar, err = NormalizeTenantWorkCalendar(*input.Calendar)
			if err != nil {
				return err
			}
			if calendar.HolidayRegion != "" {
				calendar.holidays, err = LoadRegionalHolidayLookupTx(ctx, tx, calendar.HolidayRegion)
				if err != nil {
					return err
				}
			}
		}
		preview.HolidayRegion = calendar.HolidayRegion
		if calendar.HolidayRegion != "" {
			for year := start.Year(); year <= end.Year(); year++ {
				if !calendar.holidays.HasYear(year) {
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
		return nil
	})
	if err != nil {
		return WorkCalendarPreview{}, err
	}
	return preview, nil
}

func workCalendarPreviewRange(first, last string) (time.Time, time.Time, int, error) {
	if first != "" && last != "" && validScheduleDate(first) && validScheduleDate(last) {
		start, _ := time.Parse(time.DateOnly, first)
		end, _ := time.Parse(time.DateOnly, last)
		count := WorkCalendarDayNumber(end) - WorkCalendarDayNumber(start) + 1
		if count >= 1 && count <= 366 {
			return start, end, int(count), nil
		}
	}
	return time.Time{}, time.Time{}, 0, errs.Invalid("invalid_work_calendar_range", "预览日期须按先后顺序填写，且范围为 1 至 366 天")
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
			start:   WorkCalendarDayNumber(start),
			end:     WorkCalendarDayNumber(end),
			repeat:  int64(rule.RepeatEveryDays),
			bounded: rule.UntilDate != "",
			working: rule.Working,
		})
	}
	return evaluate
}

func (calendar workCalendarEvaluator) evaluateDay(day time.Time) (bool, string, string) {
	number := WorkCalendarDayNumber(day)
	for _, rule := range calendar.rules {
		delta := number - rule.start
		if delta < 0 || (rule.bounded && number > rule.end) {
			continue
		}
		if delta == 0 || (rule.repeat > 0 && delta%rule.repeat == 0) {
			return rule.working, "rule", ""
		}
	}
	if entry, ok := calendar.holidays.Find(number); ok {
		return entry.Working, "holiday", entry.Name
	}
	return calendar.weekdays[(int(day.Weekday())+6)%7+1], "weekday", ""
}

func (calendar workCalendarEvaluator) isWorking(day time.Time) bool {
	working, _, _ := calendar.evaluateDay(day)
	return working
}
