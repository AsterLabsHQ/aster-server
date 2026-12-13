package planning

import (
	"slices"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

const jointMilestoneAnchor = "node:root:release"

func TestRecordPlanScheduleAroundMilestoneUsesBothDirections(t *testing.T) {
	const prep, child, follow, unused = "node:root:prep", "record:deliverable", "record:follow", "record:unused"
	zero := 0
	rows := []planningbiz.RecordPlanRow{
		{ID: follow, Kind: "task"},
		{ID: prep, Kind: "node", Schedule: &planningbiz.Schedule{EstimateMinutes: &zero}},
		{ID: jointMilestoneAnchor, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-15"}},
		{ID: unused, Kind: "task"},
		{ID: child, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: prep, To: jointMilestoneAnchor, Kind: taskDependencyFinishToStart},
		{From: jointMilestoneAnchor, To: follow, Kind: taskDependencyFinishToStart},
	}
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2027-01-14"}, {Date: "2027-01-18"}}
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "release", Durations: []planningbiz.RecordPlanScheduleDuration{
		{RowID: prep, Workdays: 2}, {RowID: child, Workdays: 2},
	}}
	items, err := planRecordScheduleAroundMilestone(t.Context(), calendar, rows, edges, input, jointMilestoneAnchor, []string{child}, nil)
	if err != nil || len(items) != 4 {
		t.Fatalf("preview has wrong scope: %+v, %v", items, err)
	}
	checkJointMilestoneSchedule(t, items[0], follow, "after", "2027-01-19", "2027-01-19")
	checkJointMilestoneSchedule(t, items[1], prep, "before", "2027-01-12", "2027-01-13")
	checkJointMilestoneSchedule(t, items[2], jointMilestoneAnchor, "anchor", "", "2027-01-15")
	checkJointMilestoneSchedule(t, items[3], child, "before", "2027-01-13", "2027-01-15")
	if !items[2].Fixed || items[2].Changed || items[1].Schedule.EstimateMinutes == nil || *items[1].Schedule.EstimateMinutes != zero {
		t.Fatalf("preview must retain the anchor and node estimate: %+v", items)
	}
}

func TestRecordPlanScheduleAroundMilestoneHonorsCrossSegmentAndExternalBounds(t *testing.T) {
	const prep, follow, outside = "record:prep", "record:follow", "node:root:outside"
	rows := []planningbiz.RecordPlanRow{
		{ID: prep, Kind: "task"},
		{ID: jointMilestoneAnchor, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-15"}},
		{ID: follow, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2027-01-18", DueDate: "2027-01-18"}},
		{ID: outside, Kind: "node", Schedule: &planningbiz.Schedule{DueDate: "2027-01-12"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: prep, To: jointMilestoneAnchor, Kind: taskDependencyFinishToStart},
		{From: jointMilestoneAnchor, To: follow, Kind: taskDependencyFinishToStart},
		{From: outside, To: follow, Kind: taskDependencyFinishToStart},
		{From: prep, To: follow, Rule: &planningbiz.RecordPlanDateRule{SourceRowID: prep, SourceDate: "finish",
			TargetRowID: follow, TargetDate: "start", OffsetWorkdays: 3}},
	}
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "release", FixedRowIDs: []string{follow}}
	scope, err := selectRecordPlanMilestoneScheduleScope(rows, edges, jointMilestoneAnchor, nil, nil, nil)
	if err != nil || !slices.Equal(scope.relevantRowIDs, []string{prep, jointMilestoneAnchor, follow, outside}) || scope.phaseByRowID[outside] != "" {
		t.Fatalf("authorization scope must include the external boundary: %+v, %v", scope, err)
	}
	items, err := planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, nil, nil)
	if err != nil || len(items) != 3 {
		t.Fatalf("cross-segment fixed constraint should yield a feasible proposal: %+v, %v", items, err)
	}
	checkJointMilestoneSchedule(t, items[0], prep, "before", "2027-01-12", "2027-01-12")
	if !items[2].Fixed || items[2].Changed {
		t.Fatalf("locked successor must remain fixed: %+v", items[2])
	}
	rows[3].Schedule = nil
	_, err = planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, nil, nil)
	requirePlanScheduleError(t, err, "record_plan_schedule_change_boundary_required")
	rows[3].Schedule = &planningbiz.Schedule{DueDate: "2027-01-19"}
	_, err = planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, nil, nil)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
}

func TestRecordPlanScheduleAroundMilestoneHonorsFeasibleCyclesAndExplicitOffsets(t *testing.T) {
	const owned, follow = "record:owned", "record:follow"
	rows := []planningbiz.RecordPlanRow{
		{ID: jointMilestoneAnchor, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-15"}},
		{ID: owned, Kind: "task"},
		{ID: follow, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: jointMilestoneAnchor, To: owned, Kind: taskDependencyFinishToFinish},
		{From: jointMilestoneAnchor, To: follow, Rule: &planningbiz.RecordPlanDateRule{SourceRowID: jointMilestoneAnchor, SourceDate: "finish",
			TargetRowID: follow, TargetDate: "start", OffsetWorkdays: -2}},
	}
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "release"}
	items, err := planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, []string{owned}, nil)
	if err != nil || len(items) != 3 {
		t.Fatalf("zero-offset cycle and explicit negative offset should be feasible: %+v, %v", items, err)
	}
	checkJointMilestoneSchedule(t, items[1], owned, "before", "2027-01-15", "2027-01-15")
	checkJointMilestoneSchedule(t, items[2], follow, "after", "2027-01-14", "2027-01-14")
	edges[0].Kind = taskDependencyFinishToStart
	_, err = planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, []string{owned}, nil)
	if err == nil {
		t.Fatal("a child cannot both start after and finish by the fixed milestone")
	}
}

func TestRecordPlanScheduleAroundMilestoneUsesContainmentWithoutAddingMovedRows(t *testing.T) {
	const node, child = "node:root:implementation", "record:external-child"
	rows := []planningbiz.RecordPlanRow{
		{ID: jointMilestoneAnchor, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-15"}},
		{ID: node, Kind: "node"},
		{ID: child, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2027-01-18", DueDate: "2027-01-19"}},
	}
	edges := []recordPlanScheduleEdge{{From: jointMilestoneAnchor, To: node, Kind: taskDependencyFinishToStart}}
	pair := recordPlanAutoContainmentPair{NodeRowID: node, TaskRowID: child}
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "release"}
	items, err := planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, nil, nil, pair)
	if err != nil || len(items) != 2 {
		t.Fatalf("ordinary containment should honor its fixed external child: %+v, %v", items, err)
	}
	checkJointMilestoneSchedule(t, items[1], node, "after", "2027-01-18", "2027-01-19")
	if items[1].Workdays != 2 {
		t.Fatalf("expanded node workdays are wrong: %+v", items[1])
	}
}

func TestRecordPlanScheduleAroundMilestoneRestoresExactIndependentSpans(t *testing.T) {
	const exact, expanded, successor = "node:root:exact", "node:root:expanded", "record:successor"
	const exactChild, expandedChild = "record:exact-child", "record:expanded-child"
	rows := []planningbiz.RecordPlanRow{
		{ID: jointMilestoneAnchor, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-15"}},
		{ID: exact, Kind: "node"},
		{ID: successor, Kind: "task"},
		{ID: expanded, Kind: "node"},
		{ID: exactChild, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2027-01-15", DueDate: "2027-01-15"}},
		{ID: expandedChild, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2027-01-13", DueDate: "2027-01-19"}},
	}
	edges := []recordPlanScheduleEdge{
		{From: jointMilestoneAnchor, To: exact, Kind: taskDependencyFinishToFinish},
		{From: jointMilestoneAnchor, To: expanded, Kind: taskDependencyFinishToFinish},
		{From: exact, To: successor, Rule: &planningbiz.RecordPlanDateRule{SourceRowID: exact, SourceDate: "start",
			TargetRowID: successor, TargetDate: "start"}},
	}
	pairs := []recordPlanAutoContainmentPair{
		{NodeRowID: exact, TaskRowID: exactChild},
		{NodeRowID: expanded, TaskRowID: expandedChild},
	}
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "release"}
	items, err := planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, nil, nil, pairs...)
	if err != nil || len(items) != 4 {
		t.Fatalf("mixed exact and expanded branches should remain feasible: %+v, %v", items, err)
	}
	checkJointMilestoneSchedule(t, items[1], exact, "after", "2027-01-15", "2027-01-15")
	checkJointMilestoneSchedule(t, items[2], successor, "after", "2027-01-15", "2027-01-15")
	checkJointMilestoneSchedule(t, items[3], expanded, "after", "2027-01-13", "2027-01-19")
	if items[1].Workdays != 1 || items[3].Workdays != 5 {
		t.Fatalf("nominal and expanded workdays are wrong: %+v", items)
	}
}

func TestRecordPlanScheduleAroundMilestoneRespectsAnotherOwnersDeadline(t *testing.T) {
	const prep, downstream, other, unrelated = "record:prep", "record:downstream", "node:root:other", "record:unrelated"
	rows := []planningbiz.RecordPlanRow{
		{ID: prep, Kind: "task"},
		{ID: jointMilestoneAnchor, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-15"}},
		{ID: downstream, Kind: "task"},
		{ID: other, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2027-01-18"}},
		{ID: unrelated, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: prep, To: jointMilestoneAnchor, Kind: taskDependencyFinishToStart},
		{From: jointMilestoneAnchor, To: downstream, Kind: taskDependencyFinishToStart},
		{From: prep, To: downstream, Rule: &planningbiz.RecordPlanDateRule{SourceRowID: prep, SourceDate: "finish", TargetRowID: downstream,
			TargetDate: "start", OffsetWorkdays: 3}},
	}
	ownerEdges := []recordPlanScheduleEdge{
		{From: downstream, To: other, Kind: taskDependencyFinishToFinish},
		{From: unrelated, To: other, Kind: taskDependencyFinishToFinish},
	}
	scope, err := selectRecordPlanMilestoneScheduleScope(rows, edges, jointMilestoneAnchor, nil, nil, ownerEdges)
	if err != nil || scope.phaseByRowID[other] != "" || !slices.Equal(scope.relevantRowIDs, []string{prep, jointMilestoneAnchor, downstream, other}) {
		t.Fatalf("other deadline should add exactly one fixed boundary: %+v, %v", scope, err)
	}
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "release"}
	items, err := planRecordScheduleAroundMilestone(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, jointMilestoneAnchor, nil, ownerEdges)
	if err != nil || len(items) != 3 {
		t.Fatalf("other owner's deadline should constrain dates without moving its plan: %+v, %v", items, err)
	}
	checkJointMilestoneSchedule(t, items[0], prep, "before", "2027-01-12", "2027-01-12")
	checkJointMilestoneSchedule(t, items[2], downstream, "after", "2027-01-18", "2027-01-18")
}

func checkJointMilestoneSchedule(t *testing.T, item RecordPlanScheduleItem, id, phase, start, finish string) {
	t.Helper()
	if item.RowID != id || item.MilestonePhase != phase || item.Schedule.StartDate != start || item.Schedule.DueDate != finish {
		t.Fatalf("expected %s %s [%s,%s], got %+v", id, phase, start, finish, item)
	}
}
