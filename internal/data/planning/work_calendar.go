package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

const defaultTenantStandardDailyMinutes = 480

func defaultTenantWorkCalendar() planningbiz.TenantWorkCalendar {
	return planningbiz.TenantWorkCalendar{
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules:                []planningbiz.WorkCalendarRule{},
		StandardDailyMinutes: defaultTenantStandardDailyMinutes,
	}
}

func loadTenantWorkCalendarTx(ctx context.Context, tx *sql.Tx, tenantID string) (planningbiz.TenantWorkCalendar, error) {
	var calendar planningbiz.TenantWorkCalendar
	var settings []byte
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT revision, settings FROM tenant_work_calendar_revisions
		WHERE tenant_id = $1 ORDER BY revision DESC LIMIT 1`, tenantID).Scan(&revision, &settings)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultTenantWorkCalendar(), nil
	}
	if err != nil {
		return planningbiz.TenantWorkCalendar{}, err
	}
	if err := json.Unmarshal(settings, &calendar); err != nil {
		return planningbiz.TenantWorkCalendar{}, err
	}
	if calendar.StandardDailyMinutes == 0 {
		calendar.StandardDailyMinutes = defaultTenantStandardDailyMinutes
	}
	calendar.Revision = revision
	if calendar.HolidayRegion != "" {
		calendar.Holidays, err = LoadRegionalHolidayLookupTx(ctx, tx, calendar.HolidayRegion)
		if err != nil {
			return planningbiz.TenantWorkCalendar{}, err
		}
	}
	return calendar, nil
}

// TenantWorkCalendar returns the tenant's active work calendar and edit permission flag.
func (s *Service) TenantWorkCalendar(ctx context.Context, subject authz.Subject) (planningbiz.TenantWorkCalendar, error) {
	var calendar planningbiz.TenantWorkCalendar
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
		return planningbiz.TenantWorkCalendar{}, err
	}
	return calendar, nil
}

// UpdateTenantWorkCalendar publishes a new tenant work calendar revision under the tenant lock.
func (s *Service) UpdateTenantWorkCalendar(ctx context.Context, subject authz.Subject, requestID string, input planningbiz.TenantWorkCalendar) (planningbiz.TenantWorkCalendar, error) {
	if subject.Kind() == authz.Installation || subject.Kind() == authz.Delegated {
		return planningbiz.TenantWorkCalendar{}, errs.Forbidden(errs.CodeApplicationOperationDenied, "该操作仅限成员使用")
	}
	input, err := planningbiz.NormalizeTenantWorkCalendar(input)
	if err != nil {
		return planningbiz.TenantWorkCalendar{}, err
	}
	var updated planningbiz.TenantWorkCalendar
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
			WorkingWeekdays           []int                          `json:"workingWeekdays"`
			HolidayRegion             string                         `json:"holidayRegion,omitempty"`
			Rules                     []planningbiz.WorkCalendarRule `json:"rules"`
			StandardDailyMinutes      int                            `json:"standardDailyMinutes"`
			DailyWorkTimeLimitMinutes *int                           `json:"dailyWorkTimeLimitMinutes,omitempty"`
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
		return planningbiz.TenantWorkCalendar{}, err
	}
	return updated, nil
}

// PreviewTenantWorkCalendar evaluates calendar days across a bounded range for
// either the published tenant calendar or a tenant-admin draft override.
func (s *Service) PreviewTenantWorkCalendar(ctx context.Context, subject authz.Subject, input planningbiz.WorkCalendarPreviewInput) (planningbiz.WorkCalendarPreview, error) {
	start, end, count, err := workCalendarPreviewRange(input.StartDate, input.EndDate)
	if err != nil {
		return planningbiz.WorkCalendarPreview{}, err
	}
	var preview planningbiz.WorkCalendarPreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		calendar, err := loadTenantWorkCalendarTx(ctx, tx, subject.TenantID())
		if err != nil {
			return err
		}
		preview = planningbiz.WorkCalendarPreview{Revision: calendar.Revision, Days: make([]planningbiz.WorkCalendarDay, 0, count)}
		if input.Calendar != nil {
			if err := requireTenantManagementTx(ctx, tx, subject); err != nil {
				return err
			}
			calendar, err = planningbiz.NormalizeTenantWorkCalendar(*input.Calendar)
			if err != nil {
				return err
			}
			if calendar.HolidayRegion != "" {
				calendar.Holidays, err = LoadRegionalHolidayLookupTx(ctx, tx, calendar.HolidayRegion)
				if err != nil {
					return err
				}
			}
		}
		preview.HolidayRegion = calendar.HolidayRegion
		if calendar.HolidayRegion != "" {
			for year := start.Year(); year <= end.Year(); year++ {
				if !calendar.Holidays.HasYear(year) {
					preview.HolidayDataMissing = true
					preview.MissingHolidayYears = append(preview.MissingHolidayYears, year)
				}
			}
		}
		evaluate := newWorkCalendarEvaluator(calendar)
		for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
			working, source, holidayName := evaluate.evaluateDay(day)
			preview.Days = append(preview.Days, planningbiz.WorkCalendarDay{
				Date:        day.Format(time.DateOnly),
				Working:     working,
				Source:      source,
				HolidayName: holidayName,
			})
		}
		return nil
	})
	if err != nil {
		return planningbiz.WorkCalendarPreview{}, err
	}
	return preview, nil
}

func workCalendarPreviewRange(first, last string) (time.Time, time.Time, int, error) {
	if first != "" && last != "" && planningbiz.ValidScheduleDate(first) && planningbiz.ValidScheduleDate(last) {
		start, _ := time.Parse(time.DateOnly, first)
		end, _ := time.Parse(time.DateOnly, last)
		count := planningbiz.WorkCalendarDayNumber(end) - planningbiz.WorkCalendarDayNumber(start) + 1
		if count >= 1 && count <= 366 {
			return start, end, int(count), nil
		}
	}
	return time.Time{}, time.Time{}, 0, errs.Invalid("invalid_work_calendar_range", "预览日期须按先后顺序填写，且范围为 1 至 366 天")
}

type workCalendarEvaluator struct {
	weekdays [8]bool
	rules    []evaluatedWorkCalendarRule
	holidays *planningbiz.RegionalHolidayLookup
}

type evaluatedWorkCalendarRule struct {
	start, end int64
	repeat     int64
	bounded    bool
	working    bool
}

func newWorkCalendarEvaluator(calendar planningbiz.TenantWorkCalendar) workCalendarEvaluator {
	evaluate := workCalendarEvaluator{
		rules:    make([]evaluatedWorkCalendarRule, 0, len(calendar.Rules)),
		holidays: calendar.Holidays,
	}
	for _, day := range calendar.WorkingWeekdays {
		evaluate.weekdays[day] = true
	}
	for _, rule := range calendar.Rules {
		start, _ := time.Parse(time.DateOnly, rule.Date)
		end, _ := time.Parse(time.DateOnly, rule.UntilDate)
		evaluate.rules = append(evaluate.rules, evaluatedWorkCalendarRule{
			start:   planningbiz.WorkCalendarDayNumber(start),
			end:     planningbiz.WorkCalendarDayNumber(end),
			repeat:  int64(rule.RepeatEveryDays),
			bounded: rule.UntilDate != "",
			working: rule.Working,
		})
	}
	return evaluate
}

func (calendar workCalendarEvaluator) evaluateDay(day time.Time) (bool, string, string) {
	number := planningbiz.WorkCalendarDayNumber(day)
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
