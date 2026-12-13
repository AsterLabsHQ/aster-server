package planning

import (
	"slices"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const exactScheduleRev = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestPlanRecordScheduleExactChangePreservesFiledInterval(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-05", Working: true}, {Date: "2026-12-07"}}
	oldMinutes := 75
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordBefore, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-02", DueDate: "2026-12-02"}},
		{ID: "node:" + planFixtureRecordRoot + ":origin", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-03", EstimateMinutes: &oldMinutes}},
		{ID: "record:" + planFixtureRecordAfter, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: rows[0].ID, To: rows[1].ID, Kind: taskDependencyFinishToStart},
		{From: rows[1].ID, To: rows[2].ID, Kind: taskDependencyFinishToStart},
	}
	exact := planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-08"}
	change := &RecordPlanScheduleChange{RowID: rows[1].ID, Schedule: &exact,
		ExpectedScheduleRevision: exactScheduleRev}
	for _, test := range []struct {
		direction string
		relatedID string
		date      string
	}{
		{direction: "forward", relatedID: rows[2].ID, date: "2026-12-09"},
		{direction: "backward", relatedID: rows[0].ID, date: "2026-12-03"},
	} {
		t.Run(test.direction, func(t *testing.T) {
			items, err := planRecordSchedule(t.Context(), calendar, rows, edges,
				planningbiz.RecordPlanScheduleInput{Direction: test.direction, Change: change})
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 2 {
				t.Fatalf("expected one linked activity and the filed origin, got %+v", items)
			}
			byID := indexBy(items, func(item RecordPlanScheduleItem) string { return item.RowID })
			origin := byID[change.RowID]
			related := byID[test.relatedID]
			if !origin.Schedule.Equal(&exact) || origin.Workdays != 3 || origin.Reason != "requested" || !origin.Changed ||
				!related.Schedule.Equal(&planningbiz.Schedule{StartDate: test.date, DueDate: test.date}) {
				t.Fatalf("exact origin or propagated interval differs from the request: %+v", items)
			}
		})
	}
}

func TestPlanRecordScheduleExactChangeValidatesFiledRequest(t *testing.T) {
	workdays := 1
	valid := RecordPlanScheduleChange{
		RowID: "node:" + planFixtureRecordRoot + ":origin", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"},
		ExpectedScheduleRevision: exactScheduleRev,
	}
	for _, test := range []struct {
		name   string
		change func(*RecordPlanScheduleChange)
	}{
		{name: "missing schedule revision", change: func(change *RecordPlanScheduleChange) { change.ExpectedScheduleRevision = "" }},
		{name: "short schedule revision", change: func(change *RecordPlanScheduleChange) { change.ExpectedScheduleRevision = "0" }},
		{name: "uppercase schedule revision", change: func(change *RecordPlanScheduleChange) {
			change.ExpectedScheduleRevision = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		}},
		{name: "nonhex schedule revision", change: func(change *RecordPlanScheduleChange) {
			change.ExpectedScheduleRevision = "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
		}},
		{name: "mixed dates", change: func(change *RecordPlanScheduleChange) { change.Date = "2026-12-09" }},
		{name: "mixed workdays", change: func(change *RecordPlanScheduleChange) { change.Workdays = &workdays }},
		{name: "missing finish", change: func(change *RecordPlanScheduleChange) {
			change.Schedule = &planningbiz.Schedule{StartDate: "2026-12-07"}
		}},
		{name: "revision without an exact interval", change: func(change *RecordPlanScheduleChange) {
			change.Schedule, change.Date = nil, "2026-12-09"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := valid
			test.change(&invalid)
			_, err := normalizeRecordPlanScheduleInput(planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &invalid})
			requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
		})
	}
	rows := []planningbiz.RecordPlanRow{{ID: valid.RowID, Kind: "node"}}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &valid}
	valid.Schedule = &planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-08"}
	_, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, nil, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_nonworking_date")
	valid.Schedule = &planningbiz.Schedule{StartDate: "2024-01-01", DueDate: "2026-12-08"}
	_, err = planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, nil, input)
	requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
}

func TestPlanRecordScheduleExactEstimateChangeDoesNotMoveDependencies(t *testing.T) {
	oldMinutes, zero := 75, 0
	originRevision, rootRevision, planRevision := int64(2), int64(9), int64(4)
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordBefore, Kind: "task"},
		{ID: "record:" + planFixtureRecordOrigin, Kind: "task", RecordRevision: originRevision, ScheduleRevision: exactScheduleRev, CanEditTaskDependencies: true,
			Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08", EstimateMinutes: &oldMinutes}},
		{ID: "record:" + planFixtureRecordAfter, Kind: "task"},
	}
	snapshot := recordPlanScheduleSnapshot{
		rows: rows, root: workitemmodel.Record{Revision: rootRevision}, settings: planningbiz.RecordPlanSettings{Revision: planRevision},
		calendar: defaultTenantWorkCalendar(),
		edges: []recordPlanScheduleEdge{
			{From: rows[0].ID, To: rows[1].ID, Kind: taskDependencyFinishToStart},
			{From: rows[1].ID, To: rows[2].ID, Kind: taskDependencyFinishToStart},
		},
	}
	exact := planningbiz.Schedule{StartDate: rows[1].Schedule.StartDate, DueDate: rows[1].Schedule.DueDate, EstimateMinutes: &zero}
	change := &RecordPlanScheduleChange{RowID: rows[1].ID, Schedule: &exact, ExpectedScheduleRevision: exactScheduleRev}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: change}
	items, err := snapshot.plan(t.Context(), input)
	if err != nil || len(items) != 1 || !items[0].Schedule.Equal(&exact) || !items[0].Changed {
		t.Fatalf("estimate change must update only the selected task: %+v, %v", items, err)
	}
	change.ExpectedScheduleRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	_, err = snapshot.plan(t.Context(), input)
	requirePlanScheduleError(t, err, "stale_record_plan_schedule_draft")
	change.ExpectedScheduleRevision = exactScheduleRev
	rows[1].ScheduleRevision = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	_, err = snapshot.plan(t.Context(), input)
	requirePlanScheduleError(t, err, "stale_record_plan_schedule_draft")
}

func TestPlanRecordScheduleSingleChangeForward(t *testing.T) {
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordBefore, Kind: "task", Schedule: &planningbiz.Schedule{DueDate: "2026-12-07"}},
		{ID: "record:" + planFixtureRecordOrigin, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{ID: "record:" + planFixtureRecordReview, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11"}},
		{ID: "record:" + planFixtureRecordSide, Kind: "task", Schedule: &planningbiz.Schedule{DueDate: "2026-12-16"}},
		{ID: "node:" + planFixtureRecordRoot + ":publish", Kind: "node"},
		{ID: "record:" + planFixtureRecordUnrelated, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2024-01-01", DueDate: "2026-12-31"}},
	}
	dateRule := &planningbiz.RecordPlanDateRule{
		SourceRowID: "record:" + planFixtureRecordOrigin, SourceDate: "finish", TargetRowID: "record:" + planFixtureRecordReview, TargetDate: "start", OffsetWorkdays: -1,
	}
	releaseRule := &planningbiz.RecordPlanDateRule{
		SourceRowID: "record:" + planFixtureRecordOrigin, SourceDate: "start", TargetRowID: "node:" + planFixtureRecordRoot + ":publish", TargetDate: "start", OffsetWorkdays: 6,
	}
	edges := []recordPlanScheduleEdge{
		{From: "record:" + planFixtureRecordBefore, To: "record:" + planFixtureRecordOrigin, Kind: taskDependencyFinishToStart},
		{From: "record:" + planFixtureRecordOrigin, To: "record:" + planFixtureRecordReview, Kind: taskDependencyFinishToStart},
		{From: dateRule.SourceRowID, To: dateRule.TargetRowID, Rule: dateRule},
		{From: "record:" + planFixtureRecordSide, To: "record:" + planFixtureRecordReview, Kind: taskDependencyFinishToFinish},
		{From: "record:" + planFixtureRecordReview, To: "node:" + planFixtureRecordRoot + ":publish", Kind: taskDependencyFinishToStart},
		{From: releaseRule.SourceRowID, To: releaseRule.TargetRowID, Rule: releaseRule},
	}
	input := planningbiz.RecordPlanScheduleInput{
		Direction: "forward", Change: &RecordPlanScheduleChange{RowID: "record:" + planFixtureRecordOrigin, Date: "2026-12-10"},
	}
	items, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("result includes rows outside the affected scope or missed related work: %+v", items)
	}
	want := []struct {
		row, start, finish, reason string
		days                       int
		references                 []string
	}{
		{"record:" + planFixtureRecordOrigin, "2026-12-10", "2026-12-11", "requested", 2, nil},
		{"record:" + planFixtureRecordReview, "2026-12-15", "2026-12-16", "dependency", 2, []string{"record:" + planFixtureRecordOrigin}},
		{"node:" + planFixtureRecordRoot + ":publish", "2026-12-18", "2026-12-18", "dependency", 1, []string{"record:" + planFixtureRecordOrigin, "record:" + planFixtureRecordReview}},
	}
	for index, item := range items {
		expected := want[index]
		if item.RowID != expected.row || item.Schedule.StartDate != expected.start || item.Schedule.DueDate != expected.finish ||
			item.Workdays != expected.days || item.Reason != expected.reason || !item.Changed ||
			!slices.Equal(item.RelatedRowIDs, expected.references) {
			t.Errorf("item %d: got %+v, want %+v", index, item, expected)
		}
	}
}

func TestPlanRecordScheduleSingleChangeBackwardDurationAndBoundary(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-04"}, {Date: "2026-12-05", Working: true}}
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordPreceding, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"}},
		{ID: "node:" + planFixtureRecordRoot + ":origin", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10"}},
		{ID: "record:" + planFixtureRecordAfter, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: "record:" + planFixtureRecordPreceding, To: "node:" + planFixtureRecordRoot + ":origin", Kind: taskDependencyFinishToStart},
		{From: "record:" + planFixtureRecordPreceding, To: "record:" + planFixtureRecordAfter, Kind: taskDependencyFinishToStart},
	}
	workdays := 2
	input := planningbiz.RecordPlanScheduleInput{
		Direction: "backward", Change: &RecordPlanScheduleChange{RowID: "node:" + planFixtureRecordRoot + ":origin", Workdays: &workdays},
	}
	items, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].RowID != "record:"+planFixtureRecordPreceding ||
		!items[0].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-05", DueDate: "2026-12-07"}) ||
		!slices.Equal(items[0].RelatedRowIDs, []string{"node:" + planFixtureRecordRoot + ":origin"}) ||
		!items[1].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-10"}) ||
		items[1].Reason != "requested" {
		t.Fatalf("backward adjustment did not preserve the exact finish, use the outside bound and skip the holiday: %+v", items)
	}
}

func TestPlanRecordScheduleSingleChangeNoOpAndRejections(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordBefore, Kind: "task"},
		{ID: "record:" + planFixtureRecordOrigin, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"}},
		{ID: "record:" + planFixtureRecordLater, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: "record:" + planFixtureRecordBefore, To: "record:" + planFixtureRecordOrigin, Kind: taskDependencyFinishToStart},
		{From: "record:" + planFixtureRecordOrigin, To: "record:" + planFixtureRecordLater, Kind: taskDependencyFinishToStart},
	}
	change := RecordPlanScheduleChange{RowID: "record:" + planFixtureRecordOrigin, Date: "2026-12-08"}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &change}
	items, err := planRecordSchedule(t.Context(), calendar, rows, edges, input)
	if err != nil || len(items) != 1 || items[0].RowID != change.RowID || items[0].Changed || items[0].Reason != "requested" {
		t.Fatalf("exact edit should leave unscheduled dependencies untouched: %+v, %v", items, err)
	}
	_, err = planRecordSchedule(t.Context(), calendar, rows, append(edges, recordPlanScheduleEdge{
		From: "record:" + planFixtureRecordLater, To: "record:" + planFixtureRecordBefore, Kind: taskDependencyFinishToStart,
	}), input)
	requirePlanScheduleError(t, err, "record_plan_schedule_cycle")

	change.Date = "2026-12-09"
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_boundary_required")
	rows[0].Schedule = &planningbiz.Schedule{DueDate: "2026-12-09"}
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_conflict")
	rows[0].Schedule = &planningbiz.Schedule{DueDate: "2026-12-06"}
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_boundary_required")
	change.Date = "2026-12-12"
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_nonworking_date")
	workdays := 1
	change.Date, change.Workdays, rows[1].Schedule = "", &workdays, &planningbiz.Schedule{DueDate: "2026-12-08"}
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_date_required")
	input.AnchorDate = "2026-12-08"
	_, err = planRecordSchedule(t.Context(), calendar, rows, edges, input)
	requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
}

func TestPlanRecordScheduleSingleChangeAtDateFloor(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "0001-01-02"}}
	duration := 2
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordOrigin, Kind: "task"},
		{ID: "record:" + planFixtureRecordDuration, Kind: "task", BaseDurationWorkdays: &duration},
		{ID: "record:" + planFixtureRecordVacuous, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "0001-01-04", DueDate: "0001-01-04"}},
	}
	rule := &planningbiz.RecordPlanDateRule{
		SourceRowID: "record:" + planFixtureRecordOrigin, SourceDate: "start", TargetRowID: "record:" + planFixtureRecordVacuous, TargetDate: "start", OffsetWorkdays: -1,
	}
	edges := []recordPlanScheduleEdge{
		{From: "record:" + planFixtureRecordOrigin, To: "record:" + planFixtureRecordDuration, Kind: taskDependencyFinishToFinish},
		{From: rule.SourceRowID, To: rule.TargetRowID, Rule: rule},
	}
	items, err := planRecordSchedule(t.Context(), calendar, rows, edges, planningbiz.RecordPlanScheduleInput{
		Direction: "forward", Change: &RecordPlanScheduleChange{RowID: "record:" + planFixtureRecordOrigin, Date: "0001-01-01"},
	})
	if err != nil || len(items) != 3 || !items[1].Schedule.Equal(&planningbiz.Schedule{StartDate: "0001-01-01", DueDate: "0001-01-03"}) ||
		!items[2].Schedule.Equal(rows[2].Schedule) || items[2].Changed {
		t.Fatalf("date-floor fallback must keep valid working dates and preserve duration: %+v, %v", items, err)
	}
}

func TestPlanRecordScheduleSingleChangeKeepsDatesThroughForwardChain(t *testing.T) {
	effort := 60
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordOrigin, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: "record:" + planFixtureRecordKept, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-11", EstimateMinutes: &effort}},
		{ID: "node:" + planFixtureRecordRoot + ":kept", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-14", DueDate: "2026-12-14"}},
		{ID: "record:" + planFixtureRecordTail, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: rows[0].ID, To: rows[1].ID, Kind: taskDependencyFinishToStart},
		{From: rows[1].ID, To: rows[2].ID, Kind: taskDependencyFinishToStart},
		{From: rows[2].ID, To: rows[3].ID, Kind: taskDependencyFinishToStart},
	}
	change := &RecordPlanScheduleChange{
		RowID: rows[0].ID, Date: "2026-12-08", KeepRowIDs: []string{rows[1].ID, rows[2].ID},
	}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: change}
	items, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	if err != nil || len(items) != len(rows) {
		t.Fatalf("unexpected preview: %+v, %v", items, err)
	}
	if items[0].Fixed || !items[0].Changed || items[0].Schedule.StartDate != change.Date {
		t.Fatalf("requested date is not exact: %+v", items[0])
	}
	for _, index := range []int{1, 2} {
		item := items[index]
		if !item.Fixed || item.Changed || !item.Schedule.Equal(rows[index].Schedule) ||
			item.Reason != "dependency" || !slices.Equal(item.RelatedRowIDs, []string{rows[index-1].ID}) {
			t.Fatalf("expected retained dates, effort and reason: %+v", item)
		}
	}
	if items[3].Fixed || !items[3].Changed || items[3].Schedule.StartDate != "2026-12-15" ||
		!slices.Equal(items[3].RelatedRowIDs, []string{rows[2].ID}) {
		t.Fatalf("tail should use the last retained interval: %+v", items[3])
	}
	change.Date = "2026-12-11"
	_, err = planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_keep_conflict")
}

func TestPlanRecordScheduleSingleChangeKeepsDatesBackward(t *testing.T) {
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordDraft, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-04"}},
		{ID: "record:" + planFixtureRecordReview, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{ID: "record:" + planFixtureRecordRelease, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-16", DueDate: "2026-12-16"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: rows[0].ID, To: rows[1].ID, Kind: taskDependencyFinishToStart},
		{From: rows[1].ID, To: rows[2].ID, Kind: taskDependencyFinishToStart},
	}
	change := &RecordPlanScheduleChange{RowID: rows[2].ID, Date: "2026-12-15", KeepRowIDs: []string{rows[1].ID}}
	input := planningbiz.RecordPlanScheduleInput{Direction: "backward", Change: change}
	items, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	if err != nil || len(items) != len(rows) || items[2].Schedule.DueDate != change.Date ||
		!items[1].Fixed || items[1].Changed || !items[1].Schedule.Equal(rows[1].Schedule) ||
		items[0].Schedule.DueDate != "2026-12-07" {
		t.Fatalf("backward plan should preserve review and propagate its start: %+v, %v", items, err)
	}
	change.Date = "2026-12-09"
	_, err = planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_keep_conflict")
}

func TestPlanRecordScheduleSingleChangeRejectsInvalidKeepRows(t *testing.T) {
	rows := []planningbiz.RecordPlanRow{
		{ID: "record:" + planFixtureRecordOrigin, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: "record:" + planFixtureRecordKept, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{ID: "record:" + planFixtureRecordSide, Kind: "task", Schedule: &planningbiz.Schedule{DueDate: "2026-12-10"}},
		{ID: "record:" + planFixtureRecordUnrelated, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: rows[0].ID, To: rows[1].ID, Kind: taskDependencyFinishToStart},
		{From: rows[2].ID, To: rows[1].ID, Kind: taskDependencyFinishToFinish},
	}
	change := &RecordPlanScheduleChange{RowID: rows[0].ID, Date: "2026-12-07"}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: change}
	for _, ids := range [][]string{
		{"bad"}, {rows[0].ID}, {rows[1].ID, rows[1].ID}, {rows[2].ID}, {rows[3].ID}, {"record:" + planFixtureRecordMissing},
		make([]string, maxRecordPlanScheduleRows),
	} {
		change.KeepRowIDs = ids
		_, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
		requirePlanScheduleError(t, err, "invalid_record_plan_schedule")
	}
	change.KeepRowIDs = []string{rows[1].ID}
	items, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	if err != nil || len(items) != 1 || items[0].Changed {
		t.Fatalf("a valid retention option must not reflow an exact edit: %+v, %v", items, err)
	}
	change.Date = "2026-12-08"
	_, err = planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_keep_conflict")
	for _, schedule := range []*planningbiz.Schedule{
		nil, {DueDate: "2026-12-09"}, {StartDate: "2026-12-12", DueDate: "2026-12-14"},
		{StartDate: "2026-12-11", DueDate: "2026-12-10"},
	} {
		rows[1].Schedule = schedule
		_, err := planRecordSchedule(t.Context(), defaultTenantWorkCalendar(), rows, edges, input)
		requirePlanScheduleError(t, err, "record_plan_schedule_change_keep_conflict")
	}
}

func TestNormalizeRecordPlanScheduleSingleChangeKeepRows(t *testing.T) {
	given := []string{"record:" + planFixtureRecordZ, "record:" + planFixtureRecordA}
	change := &RecordPlanScheduleChange{RowID: "record:" + planFixtureRecordOrigin, Date: "2026-12-07", KeepRowIDs: given}
	input, err := normalizeRecordPlanScheduleInput(planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: change})
	if err != nil || !slices.Equal(input.Change.KeepRowIDs, []string{"record:" + planFixtureRecordA, "record:" + planFixtureRecordZ}) ||
		!slices.Equal(given, []string{"record:" + planFixtureRecordZ, "record:" + planFixtureRecordA}) {
		t.Fatalf("keep rows must be sorted without mutating caller input: %+v, %v", input, err)
	}
}
