package planning

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestNormalizeTenantWorkCalendarAndEvaluator(t *testing.T) {
	limit := 600
	normalized, err := planningbiz.NormalizeTenantWorkCalendar(planningbiz.TenantWorkCalendar{
		Revision:                  0,
		WorkingWeekdays:           []int{5, 1, 3, 2, 4},
		HolidayRegion:             " CN ",
		StandardDailyMinutes:      420,
		DailyWorkTimeLimitMinutes: &limit,
		Rules: []planningbiz.WorkCalendarRule{
			{Date: "2026-10-01", Working: true},
			{Date: "2026-10-10", Working: false},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !slices.Equal(normalized.WorkingWeekdays, []int{1, 2, 3, 4, 5}) || normalized.HolidayRegion != "CN" ||
		normalized.StandardDailyMinutes != 420 || normalized.DailyWorkTimeLimitMinutes == nil || *normalized.DailyWorkTimeLimitMinutes != 600 {
		t.Fatalf("unexpected normalized calendar: %+v", normalized)
	}

	parse := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	normalized.Holidays = &planningbiz.RegionalHolidayLookup{
		Years: map[int]bool{2026: true},
		Days: map[int64]planningbiz.RegionalHolidayEntry{
			planningbiz.WorkCalendarDayNumber(parse("2026-10-01")): {Working: false, Name: "国庆节"},
			planningbiz.WorkCalendarDayNumber(parse("2026-10-02")): {Working: false, Name: "国庆节"},
			planningbiz.WorkCalendarDayNumber(parse("2026-10-10")): {Working: true, Name: "国庆节调休"},
		},
	}
	eval := newWorkCalendarEvaluator(normalized)
	if w, src, _ := eval.evaluateDay(parse("2026-10-01")); !w || src != "rule" {
		t.Fatalf("rule must override holiday: working=%t src=%q", w, src)
	}
	if w, src, name := eval.evaluateDay(parse("2026-10-02")); w || src != "holiday" || name != "国庆节" {
		t.Fatalf("holiday override mismatch: working=%t src=%q name=%q", w, src, name)
	}
	if w, src, _ := eval.evaluateDay(parse("2026-10-10")); w || src != "rule" {
		t.Fatalf("rule must override comp workday: working=%t src=%q", w, src)
	}

	negLimit := -1
	for _, bad := range []planningbiz.TenantWorkCalendar{
		{WorkingWeekdays: []int{1}},
		{StandardDailyMinutes: 480, Revision: -1, WorkingWeekdays: []int{1}},
		{StandardDailyMinutes: 480, Revision: 0, WorkingWeekdays: nil},
		{StandardDailyMinutes: 480, Revision: 0, WorkingWeekdays: []int{1, 1}},
		{Revision: 0, WorkingWeekdays: []int{1}, StandardDailyMinutes: 1441},
		{StandardDailyMinutes: 480, Revision: 0, WorkingWeekdays: []int{1}, DailyWorkTimeLimitMinutes: &negLimit},
		{StandardDailyMinutes: 480, Revision: 0, WorkingWeekdays: []int{1}, HolidayRegion: "cn"},
		{StandardDailyMinutes: 480, Revision: 0, WorkingWeekdays: []int{1}, Rules: []planningbiz.WorkCalendarRule{{Date: "2026-10-05", Working: true, UntilDate: "2026-10-06"}}},
	} {
		if _, err := planningbiz.NormalizeTenantWorkCalendar(bad); !errs.HasCode(err, "invalid_work_calendar") {
			t.Fatalf("expected invalid_work_calendar for %+v, got %v", bad, err)
		}
	}
}

func TestNormalizePlanningTeamAndWorkTimeModels(t *testing.T) {
	const deptID = "01978c05-7d00-7000-8000-000000000001"
	team, err := normalizePlanningTeamInput(planningbiz.CreatePlanningTeamInput{
		Name:          "  Core Delivery  ",
		Visibility:    "spaces",
		MemberIDs:     []string{"member-b", "member-a"},
		DepartmentIDs: []string{deptID},
		SpaceIDs:      []string{"space-b", "space-a"},
	})
	if err != nil {
		t.Fatalf("unexpected team error: %v", err)
	}
	if team.Name != "Core Delivery" || !slices.Equal(team.MemberIDs, []string{"member-a", "member-b"}) ||
		!slices.Equal(team.SpaceIDs, []string{"space-a", "space-b"}) {
		t.Fatalf("unexpected normalized team: %+v", team)
	}

	if _, err := normalizePlanningTeamInput(planningbiz.CreatePlanningTeamInput{Name: "Bad", Visibility: "spaces", SpaceIDs: []string{"space-a"}}); !errs.HasCode(err, "invalid_planning_team_members") {
		t.Fatalf("expected invalid_planning_team_members, got %v", err)
	}

	create := planningbiz.CreateWorkTimeEntryInput{NodeID: "build", WorkDate: "2026-12-03", Minutes: 90, Description: "  note  "}
	if err := normalizeCreateWorkTimeEntry(&create); err != nil || create.Description != "note" {
		t.Fatalf("unexpected create normalization: %+v, err=%v", create, err)
	}
	if err := normalizeCreateWorkTimeEntry(&planningbiz.CreateWorkTimeEntryInput{WorkDate: "2026-02-30", Minutes: 60}); !errs.HasCode(err, "invalid_work_time_entry") {
		t.Fatalf("expected invalid_work_time_entry for bad date, got %v", err)
	}
	if err := normalizeWorkTimeSummary(planningbiz.WorkTimeSummaryInput{GroupBy: "invalid"}); !errs.HasCode(err, "invalid_work_time_summary") {
		t.Fatalf("expected invalid_work_time_summary, got %v", err)
	}

	pct, err := workTimeSaturationPercent(90, 480)
	if err != nil || pct == nil || *pct != "18.75" {
		t.Fatalf("unexpected saturation percent: %v, err=%v", pct, err)
	}
	zeroStd, err := workTimeSaturationPercent(90, 0)
	if err != nil || zeroStd != nil {
		t.Fatalf("expected nil saturation for zero standard minutes, got %v, err=%v", zeroStd, err)
	}

	const entryID = "018dd52a-7628-71dd-9000-aaaa00000001"
	cursor, err := encodeWorkTimeEntryCursor("scope-1", planningbiz.WorkTimeEntry{ID: entryID, WorkDate: "2026-12-03"})
	if err != nil || cursor == "" {
		t.Fatalf("encode cursor failed: %q %v", cursor, err)
	}
	pos, err := decodeWorkTimeEntryCursor(cursor, "scope-1")
	if err != nil || pos.ID != entryID || pos.Date != "2026-12-03" {
		t.Fatalf("decode cursor failed: %+v %v", pos, err)
	}
	if _, err := decodeWorkTimeEntryCursor(cursor, "other-scope"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("expected scope mismatch rejection, got %v", err)
	}
	if _, err := decodeWorkTimeEntryCursor(strings.Repeat("a", 513), "scope-1"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("expected oversized cursor rejection, got %v", err)
	}

	app, err := authz.NewInstallationSubject("tenant-a", "app-a", "inst-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := requireMemberIdentity(app); !errs.HasCode(err, errs.CodeApplicationOperationDenied) {
		t.Fatalf("expected application operation denied, got %v", err)
	}
}

func TestNormalizeMemberWorkTimeInput(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	// Unsorted adjacent intervals and a 366-day leap-year span are accepted and sorted.
	normalized, err := planningbiz.NormalizeMemberWorkTimeInput(planningbiz.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 0,
		DailyMinutes:     intPtr(360),
		Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: "2026-06-04", EndDate: "2026-06-05", Minutes: 180},
			{StartDate: "2024-01-01", EndDate: "2024-12-31", Minutes: 0},
			{StartDate: "2026-06-01", EndDate: "2026-06-03", Minutes: 420},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if normalized.DailyMinutes == nil || *normalized.DailyMinutes != 360 || len(normalized.Absences) != 3 ||
		normalized.Absences[0].StartDate != "2024-01-01" ||
		normalized.Absences[1].StartDate != "2026-06-01" ||
		normalized.Absences[2].StartDate != "2026-06-04" {
		t.Fatalf("unexpected normalized member work time: %+v", normalized)
	}

	// Exactly 200 non-overlapping absences succeed; 201 fail.
	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	many := make([]planningbiz.MemberWorkTimeAbsence, 0, 201)
	for i := range 201 {
		date := base.AddDate(0, 0, i).Format(time.DateOnly)
		many = append(many, planningbiz.MemberWorkTimeAbsence{StartDate: date, EndDate: date, Minutes: 0})
	}
	if _, err := planningbiz.NormalizeMemberWorkTimeInput(planningbiz.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 0,
		Absences:         many[:200],
	}); err != nil {
		t.Fatalf("200 absences should be accepted: %v", err)
	}

	for _, bad := range []planningbiz.ReplaceMemberWorkTimeInput{
		{ExpectedRevision: -1},
		{DailyMinutes: intPtr(0)},
		{DailyMinutes: intPtr(-10)},
		{DailyMinutes: intPtr(1441)},
		{Absences: many},
		{Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "", EndDate: "2026-06-01", Minutes: 0}}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-02-30", EndDate: "2026-03-01", Minutes: 0}}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-06-05", EndDate: "2026-06-04", Minutes: 0}}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "2024-01-01", EndDate: "2025-01-01", Minutes: 0}}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-06-01", EndDate: "2026-06-01", Minutes: -1}}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-06-01", EndDate: "2026-06-01", Minutes: 1441}}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: "2026-06-01", EndDate: "2026-06-03", Minutes: 0},
			{StartDate: "2026-06-03", EndDate: "2026-06-05", Minutes: 0},
		}},
		{Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: "2026-06-01", EndDate: "2026-06-05", Minutes: 0},
			{StartDate: "2026-06-02", EndDate: "2026-06-03", Minutes: 120},
		}},
	} {
		if _, err := planningbiz.NormalizeMemberWorkTimeInput(bad); !errs.HasCode(err, planningbiz.CodeInvalidMemberWorkTime) {
			t.Fatalf("expected invalid_member_work_time for %+v, got %v", bad, err)
		}
	}
}

func TestMemberAvailableMinutes(t *testing.T) {
	parse := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	calendar := planningbiz.TenantWorkCalendar{
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		HolidayRegion:        "CN",
		StandardDailyMinutes: 480,
		Holidays: &planningbiz.RegionalHolidayLookup{
			Years: map[int]bool{2026: true},
			Days: map[int64]planningbiz.RegionalHolidayEntry{
				planningbiz.WorkCalendarDayNumber(parse("2026-10-01")): {Working: false, Name: "国庆节"},
				planningbiz.WorkCalendarDayNumber(parse("2026-10-10")): {Working: true, Name: "国庆节调休"},
			},
		},
	}
	eval := newWorkCalendarEvaluator(calendar)
	daily360 := 360
	personal := &planningbiz.MemberWorkTime{
		MemberID:     "member-a",
		DailyMinutes: &daily360,
		Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: "2026-10-01", EndDate: "2026-10-05", Minutes: 120}, // holiday + Fri + weekend + Mon
			{StartDate: "2026-10-06", EndDate: "2026-10-06", Minutes: 420}, // above personal dailyMinutes (360)
			{StartDate: "2026-10-10", EndDate: "2026-10-10", Minutes: 180}, // absence on Saturday comp workday
		},
	}
	defaultDaily := &planningbiz.MemberWorkTime{
		MemberID: "member-b",
		Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: "2026-10-06", EndDate: "2026-10-06", Minutes: 600}, // above org standard (480)
		},
	}

	cases := []struct {
		name     string
		date     string
		personal *planningbiz.MemberWorkTime
		want     int
	}{
		{"holiday stays 0 despite absence minutes", "2026-10-01", personal, 0},
		{"Friday in weekend-spanning absence", "2026-10-02", personal, 120},
		{"Saturday in weekend-spanning absence stays 0", "2026-10-03", personal, 0},
		{"Sunday in weekend-spanning absence stays 0", "2026-10-04", personal, 0},
		{"Monday in weekend-spanning absence", "2026-10-05", personal, 120},
		{"absence minutes capped at personal dailyMinutes", "2026-10-06", personal, 360},
		{"ordinary workday uses personal dailyMinutes", "2026-10-07", personal, 360},
		{"workday moved to Saturday with absence", "2026-10-10", personal, 180},
		{"workday moved to Saturday without absence uses org standard", "2026-10-10", defaultDaily, 480},
		{"absence minutes capped at org standard when dailyMinutes nil", "2026-10-06", defaultDaily, 480},
		{"workday moved to Saturday with personal dailyMinutes and no absence", "2026-10-10", &planningbiz.MemberWorkTime{DailyMinutes: &daily360}, 360},
	}
	for _, tc := range cases {
		working := eval.isWorking(parse(tc.date))
		if got := planningbiz.MemberAvailableMinutes(tc.date, working, calendar.StandardDailyMinutes, tc.personal); got != tc.want {
			t.Errorf("%s (%s): got %d, want %d", tc.name, tc.date, got, tc.want)
		}
	}
}
