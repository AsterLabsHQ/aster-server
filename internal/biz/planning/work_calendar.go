package planning

import (
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// TenantWorkCalendar holds the effective work calendar configuration for a tenant.
type TenantWorkCalendar struct {
	Revision                  int64                  `json:"revision"`
	WorkingWeekdays           []int                  `json:"workingWeekdays"`
	HolidayRegion             string                 `json:"holidayRegion,omitempty"`
	Rules                     []WorkCalendarRule     `json:"rules"`
	StandardDailyMinutes      int                    `json:"standardDailyMinutes"`
	DailyWorkTimeLimitMinutes *int                   `json:"dailyWorkTimeLimitMinutes,omitempty"`
	CanEdit                   bool                   `json:"canEdit"`
	Holidays                  *RegionalHolidayLookup `json:"-"`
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
		if rule.Date == "" || !ValidScheduleDate(rule.Date) || rule.RepeatEveryDays < 0 || rule.RepeatEveryDays > 366 ||
			(rule.UntilDate != "" && (rule.RepeatEveryDays == 0 || !ValidScheduleDate(rule.UntilDate) || rule.UntilDate < rule.Date)) {
			return TenantWorkCalendar{}, errs.Invalid("invalid_work_calendar", "规则须填写有效日期。重复间隔须为 1 至 366 天，结束日期仅适用于重复规则且不得早于起始日期")
		}
	}
	return input, nil
}
