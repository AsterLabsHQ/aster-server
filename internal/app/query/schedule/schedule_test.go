package schedule

import (
	"context"
	"net/http"
	"testing"
	"time"

	queryviews "ones.local/backend/internal/app/query/views"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

func TestValidateWindow(t *testing.T) {
	for _, valid := range [][2]string{
		{"2026-01-01", "2026-01-01"},
		{"2026-01-01", "2027-01-01"},
		{"2026-06-08", "2026-07-19"},
	} {
		if err := ValidateWindow(valid[0], valid[1]); err != nil {
			t.Errorf("expected valid window %v, got %v", valid, err)
		}
	}
	for _, bad := range [][2]string{
		{"", "2026-01-01"},
		{"2026-01-01", ""},
		{"2026-1-01", "2026-01-10"},
		{"2026-02-01", "2026-01-01"},
		{"2026-01-01", "2027-01-02"},
		{"2026-02-30", "2026-03-01"},
	} {
		err := ValidateWindow(bad[0], bad[1])
		if err == nil {
			t.Errorf("expected error for invalid window %v", bad)
			continue
		}
		mapped := errs.MapHTTP(err)
		if mapped.Status != http.StatusBadRequest || mapped.Code != "invalid_schedule_window" {
			t.Errorf("window %v mapped to %d %s, want 400 invalid_schedule_window", bad, mapped.Status, mapped.Code)
		}
	}
}

func TestNilDBRejected(t *testing.T) {
	subj, _ := authz.NewMemberSubject("t1", "m1")
	caller := queryviews.MemberCaller(subj)
	for _, svc := range []*Service{nil, NewService(nil)} {
		_, err := svc.QueryProjectViewSchedule(t.Context(), caller, "p1", "v1", Query{
			StartDate: "2026-06-01",
			EndDate:   "2026-06-10",
		})
		if err != platformdb.ErrNilDB {
			t.Fatalf("expected ErrNilDB, got %v", err)
		}
	}
}

func TestBarOverlapAndNodeFilterMatching(t *testing.T) {
	window := Query{StartDate: "2026-06-05", EndDate: "2026-06-15"}
	if !(Bar{StartDate: "2026-06-01", EndDate: "2026-06-05"}).overlaps(window) {
		t.Fatal("expected boundary end overlap")
	}
	if !(Bar{EndDate: "2026-06-10"}).overlaps(window) {
		t.Fatal("expected due-only node overlap")
	}
	if (Bar{StartDate: "2026-06-16", EndDate: "2026-06-20"}).overlaps(window) {
		t.Fatal("unexpected overlap outside window")
	}

	reqTrue, schedFalse := true, false
	filter := &queryviews.ProjectViewScheduleNodeFilter{
		ScheduleRequired: &reqTrue,
		Name:             "intake",
		Statuses:         []string{nodeActive},
		AssigneeIDs:      []string{"alice"},
		Scheduled:        &schedFalse,
	}
	bar := Bar{
		Kind:             "node",
		Title:            "Design Intake",
		Status:           nodeActive,
		AssigneeIDs:      []string{"alice", "bob"},
		ScheduleRequired: true,
		Scheduled:        false,
	}
	if !nodeMatches(bar, false, filter) {
		t.Fatal("expected unscheduled node matching all filter predicates to be included")
	}
	bar.Scheduled = true
	if nodeMatches(bar, true, filter) {
		t.Fatal("expected scheduled node to be excluded when filter.Scheduled=false")
	}
}

func TestCriticalPathEvaluatesRegionalHolidaysAndCycles(t *testing.T) {
	// Monday 2026-06-01 through Friday 2026-06-05, with Wednesday 2026-06-03 as a regional holiday.
	holidayDay, _ := time.Parse(time.DateOnly, "2026-06-03")
	cal := tenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		holidays: &planning.RegionalHolidayLookup{
			Years: map[int]bool{2026: true},
			Days: map[int64]planning.RegionalHolidayEntry{
				planning.WorkCalendarDayNumber(holidayDay): {Working: false, Name: "Midweek Holiday"},
			},
		},
	}
	eval := newWorkCalendarEvaluator(cal)
	if eval.isWorking(holidayDay) {
		t.Fatal("regional holiday should be non-working")
	}

	rows := []planRow{
		{ID: "record:a", Kind: "task", Schedule: &itemSchedule{StartDate: "2026-06-01", DueDate: "2026-06-02"}},
		{ID: "record:b", Kind: "task", Schedule: &itemSchedule{StartDate: "2026-06-04", DueDate: "2026-06-05"}},
		{ID: "record:c", Kind: "task", Schedule: &itemSchedule{StartDate: "2026-06-01", DueDate: "2026-06-01"}},
	}
	edges := []planScheduleEdge{{From: "record:a", To: "record:b", Kind: dependencyFinishToStart}}
	partial, err := computePlanCriticalPath(context.Background(), eval, rows, edges, nil, false)
	if err != nil {
		t.Fatalf("unexpected critical path error: %v", err)
	}
	if partial {
		t.Fatal("expected complete critical path")
	}
	if rows[0].CriticalPath == nil || !rows[0].CriticalPath.Critical || *rows[0].CriticalPath.TotalFloatWorkdays != 0 {
		t.Fatalf("expected task a to be critical with 0 float across holiday: %+v", rows[0].CriticalPath)
	}
	if rows[1].CriticalPath == nil || !rows[1].CriticalPath.Critical || *rows[1].CriticalPath.TotalFloatWorkdays != 0 {
		t.Fatalf("expected task b to be critical with 0 float: %+v", rows[1].CriticalPath)
	}
	if rows[2].CriticalPath == nil || rows[2].CriticalPath.Critical || *rows[2].CriticalPath.TotalFloatWorkdays != 3 {
		t.Fatalf("expected task c to have 3 working days float (Tue, Thu, Fri skipping Wed holiday): %+v", rows[2].CriticalPath)
	}

	// Cycle detection returns 409 plan_dependency_cycle with rowIds detail.
	cycleRows := []planRow{
		{ID: "record:a", Kind: "task", Schedule: &itemSchedule{StartDate: "2026-06-01", DueDate: "2026-06-02"}},
		{ID: "record:b", Kind: "task", Schedule: &itemSchedule{StartDate: "2026-06-04", DueDate: "2026-06-05"}},
	}
	cycleEdges := []planScheduleEdge{
		{From: "record:a", To: "record:b", Kind: dependencyFinishToStart},
		{From: "record:b", To: "record:a", Kind: dependencyFinishToStart},
	}
	_, err = computePlanCriticalPath(context.Background(), eval, cycleRows, cycleEdges, nil, false)
	mapped := errs.MapHTTP(err)
	if mapped.Status != http.StatusConflict || mapped.Code != "plan_dependency_cycle" {
		t.Fatalf("expected 409 plan_dependency_cycle, got %d %s (%v)", mapped.Status, mapped.Code, err)
	}
}
