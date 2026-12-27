package planning

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
)

const (
	defaultTenantStandardDailyMinutes = 480
	memberWorkTimeReadPermission      = "member_work_time.read"
	memberWorkTimeWritePermission     = "member_work_time.write"
)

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

func memberWorkTimeNotFound() error {
	return errs.Concealed(errs.CodeTenantMemberNotFound, "组织成员不存在或无法访问")
}

func staleMemberWorkTimeRevision() error {
	return errs.Conflict(planningbiz.CodeStaleMemberWorkTimeRevision, "成员工作时间已更新，请重新加载后再保存")
}

// Members can read or replace their own work time; tenant administrators can
// act for any active member; everybody else receives the unknown-member denial.
func authorizeMemberWorkTimeTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, memberID, permissionID string, lock bool) error {
	if err := requireMemberIdentity(subject); err != nil {
		return err
	}
	if _, err := authz.NewTenantContext(tx, subject, subject.TenantID(), permissionID); err != nil {
		return err
	}
	if lock {
		if err := lockTenantDirectoryTx(ctx, tx, subject.TenantID(), false); err != nil {
			return err
		}
		// Lock involved members and accounts in canonical order to stay compatible with deactivation locks.
		if memberID != subject.MemberID() && configIdentifier.MatchString(memberID) {
			if err := authzread.ShareMemberIdentities(ctx, tx, subject.TenantID(), subject.MemberID(), memberID); err != nil {
				return err
			}
		} else {
			if err := authzread.ShareMemberIdentities(ctx, tx, subject.TenantID(), subject.MemberID()); err != nil {
				return err
			}
		}
	}
	if err := requireTenantMember(ctx, tx, subject); err != nil {
		return err
	}
	if memberID == subject.MemberID() {
		return nil
	}
	if lock {
		var grantMemberID string
		err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
			WHERE (tenant_id, member_id) = ($1, $2) FOR SHARE`,
			subject.TenantID(), subject.MemberID()).Scan(&grantMemberID)
		if errors.Is(err, sql.ErrNoRows) {
			return memberWorkTimeNotFound()
		}
		if err != nil {
			return err
		}
	}
	if err := requireTenantAdminTx(ctx, tx, subject); err != nil {
		if errs.HasCode(err, errs.CodeTenantAdminRequired) {
			return memberWorkTimeNotFound()
		}
		return err
	}
	if !configIdentifier.MatchString(memberID) {
		return memberWorkTimeNotFound()
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`,
		subject.TenantID(), memberID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return memberWorkTimeNotFound()
	}
	return nil
}

func loadMemberWorkTimeTx(ctx context.Context, tx *sql.Tx, tenantID, memberID string, forUpdate bool) (planningbiz.MemberWorkTime, error) {
	const query = `SELECT array_to_json(weekday_minutes), absences, revision, updated_at
		FROM member_work_times WHERE tenant_id = $1 AND member_id = $2`
	var rawWeek, rawAbsences []byte
	var revision int64
	var updatedAt time.Time
	var row *sql.Row
	if forUpdate {
		row = tx.QueryRowContext(ctx, query+` FOR UPDATE`, tenantID, memberID)
	} else {
		row = tx.QueryRowContext(ctx, query, tenantID, memberID)
	}
	err := row.Scan(&rawWeek, &rawAbsences, &revision, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return planningbiz.MemberWorkTime{
			MemberID:        memberID,
			WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{},
			Absences:        []planningbiz.MemberWorkTimeAbsence{},
			Revision:        0,
		}, nil
	}
	if err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	workTime, err := DecodeMemberWorkTime(memberID, rawWeek, rawAbsences)
	if err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	utc := updatedAt.UTC()
	workTime.Revision, workTime.UpdatedAt = revision, &utc
	return workTime, nil
}

// DecodeMemberWorkTime reads the same weekly schedule for personal reports and workload timelines.
func DecodeMemberWorkTime(memberID string, rawWeek, rawAbsences []byte) (planningbiz.MemberWorkTime, error) {
	var week [7]int
	if err := json.Unmarshal(rawWeek, &week); err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	weekdays := make([]planningbiz.MemberWorkTimeWeekday, 0, len(week))
	for i, minutes := range week {
		if minutes > 0 {
			weekdays = append(weekdays, planningbiz.MemberWorkTimeWeekday{Weekday: i + 1, Minutes: minutes})
		}
	}
	var absences []planningbiz.MemberWorkTimeAbsence
	if err := json.Unmarshal(rawAbsences, &absences); err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	absences = sliceOrEmpty(absences)
	slices.SortFunc(absences, func(a, b planningbiz.MemberWorkTimeAbsence) int {
		return cmp.Or(strings.Compare(a.StartDate, b.StartDate), strings.Compare(a.EndDate, b.EndDate))
	})
	return planningbiz.MemberWorkTime{
		MemberID:        memberID,
		WorkingWeekdays: weekdays,
		Absences:        absences,
	}, nil
}

// MemberWorkTime returns one member's personal working time and absences.
func (s *Service) MemberWorkTime(ctx context.Context, subject authz.Subject, memberID string) (planningbiz.MemberWorkTime, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	var workTime planningbiz.MemberWorkTime
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := authorizeMemberWorkTimeTx(ctx, tx, subject, memberID, memberWorkTimeReadPermission, false); err != nil {
			return err
		}
		var err error
		workTime, err = loadMemberWorkTimeTx(ctx, tx, subject.TenantID(), memberID, false)
		return err
	})
	if err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	return workTime, nil
}

// ReplaceMemberWorkTime replaces one member's personal working time document at expectedRevision.
func (s *Service) ReplaceMemberWorkTime(ctx context.Context, subject authz.Subject, memberID string, input planningbiz.ReplaceMemberWorkTimeInput) (planningbiz.MemberWorkTime, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	input, err := planningbiz.NormalizeMemberWorkTimeInput(input)
	if err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	var updated planningbiz.MemberWorkTime
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := authorizeMemberWorkTimeTx(ctx, tx, subject, memberID, memberWorkTimeWritePermission, true); err != nil {
			return err
		}
		current, err := loadMemberWorkTimeTx(ctx, tx, subject.TenantID(), memberID, true)
		if err != nil {
			return err
		}
		if current.Revision != input.ExpectedRevision {
			return staleMemberWorkTimeRevision()
		}
		// The first save persists a revision even when both lists are empty.
		if current.Revision > 0 && slices.Equal(current.WorkingWeekdays, input.WorkingWeekdays) && slices.Equal(current.Absences, input.Absences) {
			updated = current
			return nil
		}
		rawAbsences, err := json.Marshal(input.Absences)
		if err != nil {
			return err
		}
		week := make([]int, 7)
		for _, day := range input.WorkingWeekdays {
			week[day.Weekday-1] = day.Minutes
		}
		var revision int64
		var updatedAt time.Time
		if current.Revision == 0 {
			// ON CONFLICT DO NOTHING serializes concurrent first-time creates for the same member.
			err = tx.QueryRowContext(ctx, `INSERT INTO member_work_times
				(tenant_id, member_id, weekday_minutes, absences, revision, updated_at)
				VALUES ($1, $2, $3::integer[], $4::jsonb, 1, statement_timestamp())
				ON CONFLICT (tenant_id, member_id) DO NOTHING
				RETURNING revision, updated_at`,
				subject.TenantID(), memberID, week, string(rawAbsences)).Scan(&revision, &updatedAt)
		} else {
			err = tx.QueryRowContext(ctx, `UPDATE member_work_times
				SET weekday_minutes = $3::integer[], absences = $4::jsonb, revision = revision + 1, updated_at = statement_timestamp()
				WHERE tenant_id = $1 AND member_id = $2 AND revision = $5
				RETURNING revision, updated_at`,
				subject.TenantID(), memberID, week, string(rawAbsences), current.Revision).Scan(&revision, &updatedAt)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return staleMemberWorkTimeRevision()
		}
		if err != nil {
			return err
		}
		utc := updatedAt.UTC()
		updated = planningbiz.MemberWorkTime{
			MemberID:        memberID,
			WorkingWeekdays: input.WorkingWeekdays,
			Absences:        input.Absences,
			Revision:        revision,
			UpdatedAt:       &utc,
		}
		return nil
	})
	if err != nil {
		return planningbiz.MemberWorkTime{}, err
	}
	return updated, nil
}
