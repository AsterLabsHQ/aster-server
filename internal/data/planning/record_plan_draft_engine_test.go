package planning

import (
	"errors"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

func requireDomainPlanScheduleError(t *testing.T, err error, code string) {
	t.Helper()
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != code {
		t.Fatalf("expected error %q, got %v", code, err)
	}
}

func TestRecordPlanDraftSchedulesMultipleExactActivities(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-14"}}
	zero := 0
	rows := []planningbiz.RecordPlanRow{
		{ID: "parent", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{ID: "child", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{ID: "sibling", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"}},
		{ID: "other-source", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-04"}},
		{ID: "next", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10"}},
		{ID: "boundary", Kind: "node", Schedule: &planningbiz.Schedule{DueDate: "2026-12-04"}},
		{ID: "metadata", Kind: "task"},
		{ID: "unrelated", Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: "parent", To: "next", Kind: planningmodel.TaskDependencyFinishToStart},
		{From: "other-source", To: "next", Kind: planningmodel.TaskDependencyFinishToStart},
		{From: "boundary", To: "sibling", Kind: planningmodel.TaskDependencyFinishToStart},
	}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: "parent", TaskRowID: "child"}, {NodeRowID: "parent", TaskRowID: "sibling"}}
	edits := []planningbiz.RecordPlanDraftEdit{
		{RowID: "child", Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-10", DueDate: "2026-12-11"}, Estimate: &planningbiz.RecordPlanDraftEstimate{Minutes: &zero}},
		{RowID: "other-source", Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-09", DueDate: "2026-12-10"}},
		{RowID: "metadata", Estimate: &planningbiz.RecordPlanDraftEstimate{Minutes: &zero}},
	}
	scope, err := selectRecordPlanDraftScheduleScope(rows, edges, pairs, edits, "forward")
	if err != nil || !slices.Equal(scope.relevantRowIDs, []string{"parent", "child", "sibling", "other-source", "next", "boundary", "metadata"}) {
		t.Fatalf("scope left out a protected boundary or included an unrelated row: %+v %v", scope.relevantRowIDs, err)
	}
	items, err := planRecordPlanDraft(t.Context(), calendar, rows, edges, pairs, edits, "forward")
	if err != nil || len(items) != 5 {
		t.Fatalf("unexpected changes: %+v %v", items, err)
	}
	byID := indexBy(items, func(item RecordPlanScheduleItem) string { return item.RowID })
	want := map[string]planningbiz.Schedule{
		"parent":       {StartDate: "2026-12-07", DueDate: "2026-12-11"},
		"child":        {StartDate: "2026-12-10", DueDate: "2026-12-11", EstimateMinutes: &zero},
		"other-source": {StartDate: "2026-12-09", DueDate: "2026-12-10"},
		"next":         {StartDate: "2026-12-15", DueDate: "2026-12-15"},
		"metadata":     {EstimateMinutes: &zero},
	}
	for id, schedule := range want {
		item := byID[id]
		if !item.Changed || item.Fixed || !schedule.Equal(&item.Schedule) {
			t.Errorf("wrong result for %s: %+v", id, item)
		}
	}
	if byID["parent"].Reason != "node_task_containment" || !slices.Equal(byID["next"].RelatedRowIDs, []string{"other-source", "parent"}) {
		t.Fatalf("missing dependency or containment explanations: %+v", items)
	}
	edits = append(edits, planningbiz.RecordPlanDraftEdit{RowID: "next", Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-11", DueDate: "2026-12-11"}})
	_, err = planRecordPlanDraft(t.Context(), calendar, rows, edges, pairs, edits, "forward")
	requireDomainPlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
}

func TestRecordPlanDraftBackwardAndPartialBoundary(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-14"}}
	rows := []planningbiz.RecordPlanRow{
		{ID: "first", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10"}},
		{ID: "second", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-11"}},
		{ID: "end", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"}},
		{ID: "boundary", Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2026-12-18"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: "first", To: "second", Kind: planningmodel.TaskDependencyFinishToStart},
		{From: "second", To: "end", Kind: planningmodel.TaskDependencyFinishToStart},
		{From: "end", To: "boundary", Kind: planningmodel.TaskDependencyFinishToFinish},
	}
	edits := []planningbiz.RecordPlanDraftEdit{
		{RowID: "end", Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-17", DueDate: "2026-12-17"}},
		{RowID: "first", Dates: &planningbiz.RecordPlanDraftDates{DueDate: "2026-12-15"}},
	}
	items, err := planRecordPlanDraft(t.Context(), calendar, rows, edges, nil, edits, "backward")
	if err != nil || len(items) != 3 || items[0].Schedule.StartDate != "" || items[0].Schedule.DueDate != "2026-12-15" ||
		items[1].Schedule.StartDate != "2026-12-16" || items[1].Schedule.DueDate != "2026-12-16" ||
		items[2].Schedule.StartDate != "2026-12-17" || items[2].Schedule.DueDate != "2026-12-17" {
		t.Fatalf("wrong backward changes or partial dates overwritten: %+v %v", items, err)
	}
	edits[1].Dates = &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-15"}
	_, err = planRecordPlanDraft(t.Context(), calendar, rows, edges, nil, edits, "backward")
	requireDomainPlanScheduleError(t, err, "record_plan_schedule_change_boundary_required")
}

func TestRecordPlanDraftDirectOnlyTouchesEditedCells(t *testing.T) {
	minutes, planned := 20, 3
	rows := []planningbiz.RecordPlanRow{
		{ID: "first", Kind: "task", PlannedDurationWorkdays: &planned,
			Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10", EstimateMinutes: &minutes}},
		{ID: "second", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-11", EstimateMinutes: &minutes}},
		{ID: "third", Kind: "task"},
	}
	edits := []planningbiz.RecordPlanDraftEdit{
		{RowID: "first", Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-12"}, PlannedDuration: &planningbiz.RecordPlanPlannedDuration{}},
		{RowID: "second", Estimate: &planningbiz.RecordPlanDraftEstimate{}},
	}
	items, err := planRecordPlanDraft(t.Context(), defaultTenantWorkCalendar(), rows, nil, nil, edits, "")
	if err != nil || len(items) != 2 || !items[0].PlannedDurationChanged || items[0].PlannedDurationWorkdays != nil ||
		!items[0].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-12", EstimateMinutes: &minutes}) ||
		!items[1].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-11"}) {
		t.Fatalf("direct draft overwrote unstaged fields: %+v %v", items, err)
	}
}

func TestRecordPlanDraftPlannedDurationAnchorsExistingDates(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-14"}}
	three := 3
	rows := []planningbiz.RecordPlanRow{
		{ID: "first", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-11"}},
		{ID: "second", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-16", DueDate: "2026-12-16"}},
		{ID: "undated", Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{{From: "first", To: "second", Kind: planningmodel.TaskDependencyFinishToStart}}
	edits := []planningbiz.RecordPlanDraftEdit{
		{RowID: "first", PlannedDuration: &planningbiz.RecordPlanPlannedDuration{Workdays: &three}},
		{RowID: "second", Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-12-17", DueDate: "2026-12-17"}},
		{RowID: "undated", PlannedDuration: &planningbiz.RecordPlanPlannedDuration{Workdays: &three}},
	}
	items, err := planRecordPlanDraft(t.Context(), calendar, rows, edges, nil, edits, "forward")
	if err != nil || len(items) != 3 || items[0].Schedule.StartDate != "2026-12-11" || items[0].Schedule.DueDate != "2026-12-16" ||
		!items[0].PlannedDurationChanged || !equalRecordPlanDuration(items[0].PlannedDurationWorkdays, &three) ||
		!items[2].PlannedDurationChanged || items[2].Schedule.StartDate != "" || items[2].Schedule.DueDate != "" {
		t.Fatalf("wrong planned duration changes: %+v %v", items, err)
	}
}
