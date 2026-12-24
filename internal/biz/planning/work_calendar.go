package planning

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	MaxMemberWorkTimeAbsences       = 200
	MaxMemberWorkTimeAbsenceDays    = 366
	CodeInvalidMemberWorkTime       = "invalid_member_work_time"
	CodeStaleMemberWorkTimeRevision = "stale_member_work_time_revision"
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

// MemberWorkTime holds one member's personal daily working minutes and absences.
type MemberWorkTime struct {
	MemberID     string                  `json:"memberId"`
	DailyMinutes *int                    `json:"dailyMinutes,omitempty"`
	Absences     []MemberWorkTimeAbsence `json:"absences"`
	Revision     int64                   `json:"revision"`
	UpdatedAt    *time.Time              `json:"updatedAt,omitempty"`
}

// MemberWorkTimeAbsence holds the working minutes available on each day of an inclusive date span.
type MemberWorkTimeAbsence struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
	Minutes   int    `json:"minutes"`
}

// ReplaceMemberWorkTimeInput replaces one member's working time document at expectedRevision.
type ReplaceMemberWorkTimeInput struct {
	ExpectedRevision int64                   `json:"expectedRevision"`
	DailyMinutes     *int                    `json:"dailyMinutes"`
	Absences         []MemberWorkTimeAbsence `json:"absences"`
}

// NormalizeMemberWorkTimeInput validates and sorts a member work time replacement input.
func NormalizeMemberWorkTimeInput(input ReplaceMemberWorkTimeInput) (ReplaceMemberWorkTimeInput, error) {
	if input.ExpectedRevision < 0 {
		return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "成员工作时间修订号须为非负整数")
	}
	if input.DailyMinutes != nil {
		if *input.DailyMinutes < 1 || *input.DailyMinutes > 1440 {
			return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "个人标准日工时须为 1 至 1440 分钟")
		}
		daily := *input.DailyMinutes
		input.DailyMinutes = &daily
	}
	if len(input.Absences) > MaxMemberWorkTimeAbsences {
		return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "请假或调整时段最多 200 条")
	}
	absences := make([]MemberWorkTimeAbsence, 0, len(input.Absences))
	for _, absence := range input.Absences {
		if !validate.ValidRequiredDate(absence.StartDate) || !validate.ValidRequiredDate(absence.EndDate) || absence.EndDate < absence.StartDate {
			return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "请假或调整时段须填写有效日期，且结束日期不得早于开始日期")
		}
		start, _ := time.Parse(time.DateOnly, absence.StartDate)
		end, _ := time.Parse(time.DateOnly, absence.EndDate)
		if WorkCalendarDayNumber(end)-WorkCalendarDayNumber(start)+1 > MaxMemberWorkTimeAbsenceDays {
			return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "单条请假或调整时段最多包含 366 天")
		}
		if absence.Minutes < 0 || absence.Minutes > 1440 {
			return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "请假或调整时段的可用工时须为 0 至 1440 分钟")
		}
		absences = append(absences, absence)
	}
	slices.SortFunc(absences, func(a, b MemberWorkTimeAbsence) int {
		return cmp.Or(strings.Compare(a.StartDate, b.StartDate), strings.Compare(a.EndDate, b.EndDate))
	})
	for i := 1; i < len(absences); i++ {
		if absences[i].StartDate <= absences[i-1].EndDate {
			return ReplaceMemberWorkTimeInput{}, errs.Invalid(CodeInvalidMemberWorkTime, "请假或调整时段不能重叠")
		}
	}
	input.Absences = absences
	return input, nil
}

// MemberAvailableMinutes returns a member's available minutes on one date.
// Non-working days of the organization calendar always yield 0.
func MemberAvailableMinutes(date string, orgWorking bool, orgStandardDailyMinutes int, personal *MemberWorkTime) int {
	if !orgWorking {
		return 0
	}
	daily := orgStandardDailyMinutes
	if personal != nil && personal.DailyMinutes != nil {
		daily = *personal.DailyMinutes
	}
	if personal != nil {
		for _, absence := range personal.Absences {
			if absence.StartDate <= date && date <= absence.EndDate {
				return min(absence.Minutes, daily)
			}
		}
	}
	return daily
}
