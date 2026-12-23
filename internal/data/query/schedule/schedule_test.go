package schedule

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func TestValidateWindow(t *testing.T) {
	for _, valid := range [][2]string{
		{"2026-01-01", "2026-01-01"},
		{"2026-01-01", "2036-01-08"},
		{"2026-06-08", "2026-07-19"},
	} {
		if err := schedulequery.ValidateWindow(valid[0], valid[1]); err != nil {
			t.Errorf("expected valid window %v, got %v", valid, err)
		}
	}
	for _, bad := range [][2]string{
		{"", "2026-01-01"},
		{"2026-01-01", ""},
		{"2026-1-01", "2026-01-10"},
		{"2026-02-01", "2026-01-01"},
		{"2026-01-01", "2036-01-09"},
		{"2026-02-30", "2026-03-01"},
	} {
		err := schedulequery.ValidateWindow(bad[0], bad[1])
		if err == nil {
			t.Errorf("expected error for invalid window %v", bad)
			continue
		}
		mapped := httperr.MapHTTP(err)
		if mapped.Status != http.StatusBadRequest || mapped.Code != "invalid_schedule_window" {
			t.Errorf("window %v mapped to %d %s, want 400 invalid_schedule_window", bad, mapped.Status, mapped.Code)
		}
	}
}

func TestNilDBRejected(t *testing.T) {
	subj, _ := authz.NewMemberSubject("t1", "m1")
	caller := viewsquery.MemberCaller(subj)
	for _, svc := range []*Service{nil, NewService(nil)} {
		_, err := svc.QueryProjectViewSchedule(t.Context(), caller, "p1", "v1", schedulequery.Query{
			StartDate: "2026-06-01",
			EndDate:   "2026-06-10",
		})
		if err != platformdb.ErrNilDB {
			t.Fatalf("expected ErrNilDB, got %v", err)
		}
	}
}

func TestBarOverlapAndNodeFilterMatching(t *testing.T) {
	window := schedulequery.Query{StartDate: "2026-06-05", EndDate: "2026-06-15"}
	if !(schedulequery.Bar{StartDate: "2026-06-01", EndDate: "2026-06-05"}).Overlaps(window) {
		t.Fatal("expected boundary end overlap")
	}
	if !(schedulequery.Bar{EndDate: "2026-06-10"}).Overlaps(window) {
		t.Fatal("expected due-only node overlap")
	}
	if (schedulequery.Bar{StartDate: "2026-06-16", EndDate: "2026-06-20"}).Overlaps(window) {
		t.Fatal("unexpected overlap outside window")
	}

	reqTrue, schedFalse := true, false
	filter := &viewsquery.ProjectViewScheduleNodeFilter{
		ScheduleRequired: &reqTrue,
		Name:             "intake",
		Statuses:         []string{nodeActive},
		AssigneeIDs:      []string{"alice"},
		Scheduled:        &schedFalse,
	}
	bar := schedulequery.Bar{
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
		holidays: &planningbiz.RegionalHolidayLookup{
			Years: map[int]bool{2026: true},
			Days: map[int64]planningbiz.RegionalHolidayEntry{
				planningbiz.WorkCalendarDayNumber(holidayDay): {Working: false, Name: "Midweek Holiday"},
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
	mapped := httperr.MapHTTP(err)
	if mapped.Status != http.StatusConflict || mapped.Code != "plan_dependency_cycle" {
		t.Fatalf("expected 409 plan_dependency_cycle, got %d %s (%v)", mapped.Status, mapped.Code, err)
	}
}

func TestMarkDependenciesComparesTheDatesOnWorkdays(t *testing.T) {
	// Monday 2026-06-01 to Friday 2026-06-05, then Monday 2026-06-08.
	calendar := newWorkCalendarEvaluator(tenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5}})
	bar := func(id, start, end string, critical bool) schedulequery.Bar {
		return schedulequery.Bar{ActivityID: id, StartDate: start, EndDate: end, Scheduled: true, CriticalPath: &schedulequery.RowCriticalPath{Critical: critical}}
	}
	page := schedulequery.Page{
		Bars: []schedulequery.Bar{
			bar("thursday", "2026-06-01", "2026-06-04", true), bar("friday", "2026-06-05", "2026-06-05", true),
			bar("weekend", "2026-06-05", "2026-06-07", true), bar("due only", "", "2026-06-05", false),
		},
		PeerBars: []schedulequery.Bar{bar("monday", "2026-06-08", "2026-06-09", true)},
	}
	offset, unlinked := 3, false
	for _, test := range []struct {
		from, to, kind     string
		rule, unlinked     bool
		violated, critical bool
	}{
		{from: "thursday", to: "friday", kind: dependencyFinishToStart, critical: true},
		{from: "thursday", to: "friday", kind: dependencyFinishToStart, unlinked: true},
		{from: "friday", to: "monday", kind: dependencyFinishToStart, critical: true},
		{from: "weekend", to: "monday", kind: dependencyFinishToStart, critical: true},
		{from: "thursday", to: "monday", kind: dependencyFinishToStart},
		{from: "friday", to: "thursday", kind: dependencyFinishToStart, violated: true, critical: true},
		{from: "friday", to: "due only", kind: dependencyFinishToStart, violated: true},
		{from: "friday", to: "weekend", kind: dependencyFinishToFinish, critical: true},
		{from: "thursday", to: "friday", kind: dependencyFinishToFinish},
		{from: "friday", to: "thursday", kind: dependencyFinishToFinish, violated: true, critical: true},
		// Three workdays from Friday to the finish end on Tuesday.
		{from: "friday", to: "monday", kind: dateRuleStartToFinish, rule: true},
		{from: "monday", to: "friday", kind: dateRuleStartToFinish, rule: true, violated: true},
		{from: "friday", to: "not on the page", kind: dependencyFinishToStart},
	} {
		edge := schedulequery.Dependency{Predecessor: schedulequery.Endpoint{ActivityID: test.from}, Target: schedulequery.Endpoint{ActivityID: test.to},
			Kind: test.kind, Source: "dependency"}
		if test.rule {
			edge.Source, edge.OffsetWorkdays = "date_rule", &offset
		}
		if test.unlinked {
			edge.ScheduleLinked = &unlinked
		}
		page.Dependencies = []schedulequery.Dependency{edge}
		markDependencies(calendar, &page)
		if got := page.Dependencies[0]; got.Violated != test.violated || got.Critical != test.critical {
			t.Errorf("%s %s %s: violated %t, critical %t", test.from, test.kind, test.to, got.Violated, got.Critical)
		}
	}
}
