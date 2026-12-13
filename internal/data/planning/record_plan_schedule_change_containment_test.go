package planning

import (
	"slices"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestRecordPlanScheduleChangeContainmentPreservesExactOriginAndKeep(t *testing.T) {
	// Namespace separators simulate the IDs used by the multi-plan scheduler.
	const (
		parent = "project-a/plan-a/node:root:owner"
		origin = "project-a/plan-a/record:origin"
		kept   = "project-a/plan-a/record:kept"
		next   = "project-b/plan-b/record:next"
		bound  = "project-a/plan-a/record:boundary"
		other  = "project-a/plan-a/record:unrelated"
	)
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-14"}}
	working := newWorkCalendarEvaluator(calendar)
	oldEstimate, zero := 70, 0
	rows := []planningbiz.RecordPlanRow{
		{ID: parent, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		{ID: origin, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09", EstimateMinutes: &oldEstimate}},
		{ID: kept, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"}},
		{ID: next, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10"}},
		{ID: bound, Kind: "task", Schedule: &planningbiz.Schedule{DueDate: "2026-12-04"}},
		{ID: other, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: parent, To: next, Kind: taskDependencyFinishToStart},
		{From: bound, To: kept, Kind: taskDependencyFinishToStart},
	}
	pairs := []recordPlanAutoContainmentPair{
		{NodeRowID: parent, TaskRowID: origin}, {NodeRowID: parent, TaskRowID: kept},
	}
	scope, err := selectRecordPlanChangeContainmentScope(rows, edges, origin, 1, pairs)
	if err != nil || len(scope.pairs) != 2 || !slices.Equal(scope.relevantRowIDs, []string{parent, origin, kept, next, bound}) ||
		scope.affectedRowIDs[bound] || !scope.affectedRowIDs[next] {
		t.Fatalf("incorrect qualified scope or fixed boundary: %+v, %v", scope, err)
	}
	exact := planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11", EstimateMinutes: &zero}
	change := RecordPlanScheduleChange{RowID: origin, Schedule: &exact, KeepRowIDs: []string{kept}}
	items, err := planRecordScheduleChangeWithContainment(t.Context(), working, rows, edges, change, 1, pairs)
	if err != nil || len(items) != 4 {
		t.Fatalf("incorrect result: %+v, %v", items, err)
	}
	byID := indexBy(items, func(item RecordPlanScheduleItem) string { return item.RowID })
	requested, owner, sibling, related := byID[origin], byID[parent], byID[kept], byID[next]
	if !requested.Schedule.Equal(&exact) || !requested.Changed || requested.Fixed || requested.Reason != "requested" {
		t.Errorf("the exact requested interval or zero estimate was changed: %+v", requested)
	}
	if owner.Schedule.StartDate != "2026-12-07" || owner.Schedule.DueDate != "2026-12-11" || owner.Workdays != 5 ||
		owner.Reason != "node_task_containment" || !slices.Equal(owner.RelatedRowIDs, []string{kept, origin}) {
		t.Errorf("owner did not expand exactly to cover both members: %+v", owner)
	}
	if !sibling.Fixed || sibling.Changed || !sibling.Schedule.Equal(rows[2].Schedule) {
		t.Errorf("kept sibling moved: %+v", sibling)
	}
	if related.Schedule.StartDate != "2026-12-15" || related.Schedule.DueDate != "2026-12-15" ||
		related.Reason != "dependency" || !slices.Equal(related.RelatedRowIDs, []string{parent}) {
		t.Errorf("genuine dependency did not skip the weekend and holiday: %+v", related)
	}

	change.KeepRowIDs = append(change.KeepRowIDs, parent)
	_, err = planRecordScheduleChangeWithContainment(t.Context(), working, rows, edges, change, 1, pairs)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_keep_conflict")

	// An estimate-only request never opens the containment closure.
	estimateOnly := *rows[1].Schedule
	estimateOnly.EstimateMinutes = &zero
	change.Schedule, change.KeepRowIDs = &estimateOnly, nil
	items, err = planRecordScheduleChangeWithContainment(t.Context(), working, rows, edges, change, 1, pairs)
	if err != nil || len(items) != 1 || !items[0].Schedule.Equal(&estimateOnly) {
		t.Fatalf("estimate-only request triggered containment: %+v, %v", items, err)
	}
}

func TestRecordPlanScheduleChangeContainmentBackward(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-12-14"}}
	working := newWorkCalendarEvaluator(calendar)
	rows := []planningbiz.RecordPlanRow{
		{ID: "before", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{ID: "owner", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-16", DueDate: "2026-12-17"}},
		{ID: "origin", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-16", DueDate: "2026-12-16"}},
		{ID: "kept", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-17", DueDate: "2026-12-18"}},
		{ID: "after", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-21"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: "before", To: "owner", Kind: taskDependencyFinishToStart},
		{From: "owner", To: "after", Kind: taskDependencyFinishToStart},
	}
	pairs := []recordPlanAutoContainmentPair{
		{NodeRowID: "owner", TaskRowID: "origin"}, {NodeRowID: "owner", TaskRowID: "kept"},
	}
	exact := planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-15"}
	change := RecordPlanScheduleChange{RowID: "origin", Schedule: &exact, KeepRowIDs: []string{"kept"}}
	items, err := planRecordScheduleChangeWithContainment(t.Context(), working, rows, edges, change, -1, pairs)
	if err != nil || len(items) != 4 {
		t.Fatalf("incorrect backward result: %+v, %v", items, err)
	}
	byID := indexBy(items, func(item RecordPlanScheduleItem) string { return item.RowID })
	if requested := byID["origin"]; !requested.Schedule.Equal(&exact) || requested.Workdays != 2 {
		t.Errorf("backward changed the exact request: %+v", requested)
	}
	if owner := byID["owner"]; owner.Schedule.StartDate != "2026-12-11" || owner.Schedule.DueDate != "2026-12-18" || owner.Workdays != 5 ||
		owner.Reason != "node_task_containment" {
		t.Errorf("backward owner did not widen only as needed: %+v", owner)
	}
	if before := byID["before"]; before.Schedule.DueDate != "2026-12-10" {
		t.Errorf("genuine dependency did not recalculate backward: %+v", before)
	}
	if kept := byID["kept"]; !kept.Fixed || kept.Changed {
		t.Errorf("backward moved the kept activity: %+v", kept)
	}
}

func TestRecordPlanScheduleChangeContainmentUsesOnlyChangedMemberDependencyDates(t *testing.T) {
	working := newWorkCalendarEvaluator(defaultTenantWorkCalendar())
	rows := []planningbiz.RecordPlanRow{
		{ID: "origin", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"}},
		{ID: "owner", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-09"}},
		{ID: "sibling", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: "sibling-dependent", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-21", DueDate: "2026-12-21"}},
		{ID: "owner-start-dependent", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-21", DueDate: "2026-12-21"}},
		{ID: "owner-finish-dependent", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
	}
	rule := &planningbiz.RecordPlanDateRule{SourceRowID: "owner", SourceDate: "start", TargetRowID: "owner-start-dependent", TargetDate: "start"}
	edges := []recordPlanScheduleEdge{
		{From: "sibling", To: "sibling-dependent", Kind: taskDependencyFinishToStart},
		{From: rule.SourceRowID, To: rule.TargetRowID, Rule: rule},
		{From: "owner", To: "owner-finish-dependent", Kind: taskDependencyFinishToStart},
	}
	pairs := []recordPlanAutoContainmentPair{
		{NodeRowID: "owner", TaskRowID: "origin"}, {NodeRowID: "owner", TaskRowID: "sibling"},
	}
	change := RecordPlanScheduleChange{RowID: "origin", Schedule: &planningbiz.Schedule{StartDate: "2026-12-11", DueDate: "2026-12-11"}}
	items, err := planRecordScheduleChangeWithContainment(t.Context(), working, rows, edges, change, 1, pairs)
	if err != nil || len(items) != len(rows) {
		t.Fatalf("incorrect scoped result: %+v, %v", items, err)
	}
	byID := indexBy(items, func(item RecordPlanScheduleItem) string { return item.RowID })
	for _, id := range []string{"sibling", "sibling-dependent", "owner-start-dependent"} {
		if byID[id].Changed {
			t.Errorf("unchanged dependency endpoint caused %s to move: %+v", id, byID[id])
		}
	}
	if related := byID["owner-finish-dependent"]; !related.Changed || related.Schedule.DueDate != "2026-12-14" {
		t.Errorf("changed dependency endpoint did not move dependent: %+v", related)
	}
}

func TestRecordPlanScheduleChangeContainmentHonorsScheduleSpanLimit(t *testing.T) {
	working := newWorkCalendarEvaluator(defaultTenantWorkCalendar())
	rows := []planningbiz.RecordPlanRow{
		{ID: "owner", Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: "origin", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: "kept", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
	}
	pairs := []recordPlanAutoContainmentPair{
		{NodeRowID: "owner", TaskRowID: "origin"}, {NodeRowID: "owner", TaskRowID: "kept"},
	}
	change := RecordPlanScheduleChange{
		RowID: "origin", Schedule: &planningbiz.Schedule{StartDate: "2029-01-01", DueDate: "2029-01-01"},
		KeepRowIDs: []string{"kept"},
	}
	_, err := planRecordScheduleChangeWithContainment(t.Context(), working, rows, nil, change, 1, pairs)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_keep_conflict")
}
