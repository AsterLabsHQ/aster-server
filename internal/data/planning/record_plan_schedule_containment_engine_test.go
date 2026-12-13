package planning

import (
	"slices"
	"testing"
	"time"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestRecordPlanScheduleWithContainmentForwardAndBackward(t *testing.T) {
	const kick = "node:root:kickoff"
	const node = "node:root:production"
	const task = "record:cut"
	const release = "node:root:release"
	const publish = "record:publish"
	zero := 0
	rows := []planningbiz.RecordPlanRow{
		{ID: kick, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-11-27", DueDate: "2026-11-27"}},
		{ID: node, Kind: "node", Schedule: &planningbiz.Schedule{EstimateMinutes: &zero}},
		{ID: task, Kind: "task"},
		{ID: release, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-03"}},
		{ID: publish, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{
		{From: kick, To: node, Kind: taskDependencyFinishToStart},
		{From: node, To: task, Rule: &planningbiz.RecordPlanDateRule{SourceRowID: node, SourceDate: "start", TargetRowID: task, TargetDate: "start"}},
		{From: node, To: release, Kind: taskDependencyFinishToStart},
		{From: task, To: release, Kind: taskDependencyFinishToStart},
		{From: node, To: publish, Kind: taskDependencyFinishToStart},
	}
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []planningbiz.WorkCalendarRule{{Date: "2026-11-30"}}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: node, TaskRowID: task}}
	for _, variation := range []struct{ direction, anchor string }{{"forward", "2026-11-27"}, {"backward", "2026-12-03"}} {
		t.Run(variation.direction, func(t *testing.T) {
			input := planningbiz.RecordPlanScheduleInput{Direction: variation.direction, AnchorDate: variation.anchor,
				FixedRowIDs: []string{kick, release}, Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: task, Workdays: 2}}}
			items, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, pairs)
			if err != nil {
				t.Fatal(err)
			}
			if got := items[1]; !got.Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-02", EstimateMinutes: &zero}) ||
				got.Workdays != 2 || got.Reason != "node_task_containment" || !slices.Equal(got.RelatedRowIDs, []string{task}) {
				t.Fatalf("expected envelope node to span its two-day task across calendar exceptions: %+v", got)
			}
			if !items[2].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-02"}) || items[2].Workdays != 2 ||
				!items[0].Schedule.Equal(rows[0].Schedule) || !items[3].Schedule.Equal(rows[3].Schedule) ||
				!items[4].Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-03"}) {
				t.Fatalf("expected task duration and fixed milestones to survive, and successor to follow envelope: %+v", items)
			}
			ordinary, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, nil)
			if err != nil || ordinary[1].Workdays != 1 || ordinary[1].Schedule.DueDate != "2026-12-01" || ordinary[1].Reason != "" {
				t.Fatalf("same rules without containment must retain normal dates: %+v, %v", ordinary, err)
			}
			rowsWithFixedNode := slices.Clone(rows)
			rowsWithFixedNode[1].Schedule = &planningbiz.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-01"}
			input.FixedRowIDs = append(input.FixedRowIDs, node)
			_, err = planRecordScheduleWithContainment(t.Context(), calendar, rowsWithFixedNode, edges, input, pairs)
			requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
		})
	}
}

func TestRecordPlanScheduleWithContainmentEndpointCycles(t *testing.T) {
	const node = "node:root:review"
	const task = "record:proof"
	rows := []planningbiz.RecordPlanRow{{ID: node, Kind: "node"}, {ID: task, Kind: "task"}}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: node, TaskRowID: task}}
	calendar := defaultTenantWorkCalendar()
	for _, direction := range []string{"forward", "backward"} {
		t.Run(direction, func(t *testing.T) {
			input := planningbiz.RecordPlanScheduleInput{Direction: direction, AnchorDate: "2026-12-03"}
			edges := []recordPlanScheduleEdge{{From: node, To: task, Kind: taskDependencyFinishToFinish}}
			items, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, pairs)
			if err != nil || !items[0].Schedule.Equal(&items[1].Schedule) || items[0].Reason != "" || len(items[0].RelatedRowIDs) != 0 {
				t.Fatalf("zero-offset endpoint cycle must remain feasible without claiming a span extension: %+v, %v", items, err)
			}
			edges[0].Kind = taskDependencyFinishToStart
			_, err = planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, pairs)
			requirePlanScheduleError(t, err, "record_plan_schedule_cycle")
		})
	}
}

func TestRecordPlanScheduleWithContainmentRespectsSpanLimit(t *testing.T) {
	const node = "node:root:review"
	const late = "record:late"
	rows := []planningbiz.RecordPlanRow{{ID: node, Kind: "node"}, {ID: late, Kind: "task",
		Schedule: &planningbiz.Schedule{StartDate: "2027-12-03", DueDate: "2027-12-03"}}}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: "2026-01-02", FixedRowIDs: []string{late}}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: node, TaskRowID: late}}
	calendar := defaultTenantWorkCalendar()
	items, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, nil, input, pairs)
	if err != nil || items[0].Workdays != 1 || !items[0].Schedule.Equal(rows[1].Schedule) || !items[1].Schedule.Equal(rows[1].Schedule) {
		t.Fatalf("movable start should advance to cover the late fixed child without extra days: %+v, %v", items, err)
	}
	const early = "record:early"
	last, _ := time.Parse(time.DateOnly, rows[1].Schedule.DueDate)
	first, err := seekRecordPlanWorkday(t.Context(), newWorkCalendarEvaluator(calendar), last, -1, maxRecordPlanWorkdays)
	if err != nil {
		t.Fatal(err)
	}
	day := first.Format(time.DateOnly)
	rows = append(rows, planningbiz.RecordPlanRow{ID: early, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: day, DueDate: day}})
	input.FixedRowIDs = append(input.FixedRowIDs, early)
	pairs = append(pairs, recordPlanAutoContainmentPair{NodeRowID: node, TaskRowID: early})
	items, err = planRecordScheduleWithContainment(t.Context(), calendar, rows, nil, input, pairs)
	if err != nil || items[0].Workdays != maxRecordPlanWorkdays || items[0].Schedule.StartDate != day || items[0].Schedule.DueDate != rows[1].Schedule.DueDate {
		t.Fatalf("both fixed dates should be accepted at the maximum duration: %+v, %v", items, err)
	}
	rows[2].Schedule = &planningbiz.Schedule{StartDate: input.AnchorDate, DueDate: input.AnchorDate}
	_, err = planRecordScheduleWithContainment(t.Context(), calendar, rows, nil, input, pairs)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
}

func TestRecordPlanScheduleWithContainmentLeavesCoveredDatesAlone(t *testing.T) {
	const fixed = "node:root:milestone"
	const node = "node:root:review"
	const task = "record:proof"
	const monday = "2026-12-07"
	const friday = "2026-12-11"
	for _, direction := range []string{"forward", "backward"} {
		t.Run(direction, func(t *testing.T) {
			anchor, covered := monday, friday
			bound := planningbiz.RecordPlanDateRule{SourceRowID: fixed, SourceDate: "finish", TargetRowID: node, TargetDate: "finish", OffsetWorkdays: 4}
			link := planningbiz.RecordPlanDateRule{SourceRowID: node, SourceDate: "start", TargetRowID: task, TargetDate: "start"}
			if direction == "backward" {
				anchor, covered = friday, monday
				bound = planningbiz.RecordPlanDateRule{SourceRowID: node, SourceDate: "start", TargetRowID: fixed, TargetDate: "start", OffsetWorkdays: 4}
				link = planningbiz.RecordPlanDateRule{SourceRowID: task, SourceDate: "finish", TargetRowID: node, TargetDate: "finish"}
			}
			rows := []planningbiz.RecordPlanRow{{ID: fixed, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: anchor, DueDate: anchor}},
				{ID: node, Kind: "node"}, {ID: task, Kind: "task"}}
			edges := []recordPlanScheduleEdge{{From: bound.SourceRowID, To: bound.TargetRowID, Rule: &bound},
				{From: link.SourceRowID, To: link.TargetRowID, Rule: &link}}
			pairs := []recordPlanAutoContainmentPair{{NodeRowID: node, TaskRowID: task}}
			input := planningbiz.RecordPlanScheduleInput{Direction: direction, AnchorDate: anchor, FixedRowIDs: []string{fixed}}
			for _, mixed := range []bool{false, true} {
				if mixed {
					const otherNode = "node:root:production"
					const otherTask = "record:cut"
					rows = append(rows, planningbiz.RecordPlanRow{ID: otherNode, Kind: "node"}, planningbiz.RecordPlanRow{ID: otherTask, Kind: "task"})
					pairs = append(pairs, recordPlanAutoContainmentPair{NodeRowID: otherNode, TaskRowID: otherTask})
					input.Durations = []planningbiz.RecordPlanScheduleDuration{{RowID: otherTask, Workdays: 2}}
				}
				items, err := planRecordScheduleWithContainment(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, pairs)
				if err != nil {
					t.Fatal(err)
				}
				if got := items[1]; !got.Schedule.Equal(&planningbiz.Schedule{StartDate: covered, DueDate: covered}) || !items[2].Schedule.Equal(&got.Schedule) ||
					got.Workdays != 1 || got.Reason != "" || len(got.RelatedRowIDs) != 0 {
					t.Fatalf("covered one-day node and task must keep their ordinary dates (mixed=%v): %+v", mixed, items)
				}
				if mixed && (items[3].Workdays != 2 || items[3].Reason != "node_task_containment") {
					t.Fatalf("the other pair should widen within the same calculation: %+v", items[3])
				}
			}
		})
	}
}

func TestRecordPlanScheduleWithContainmentTightensToEarlyChild(t *testing.T) {
	const fixed = "node:root:milestone"
	const node = "node:root:review"
	const task = "record:proof"
	rows := []planningbiz.RecordPlanRow{{ID: fixed, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"}},
		{ID: node, Kind: "node"}, {ID: task, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"}}}
	rule := &planningbiz.RecordPlanDateRule{SourceRowID: fixed, SourceDate: "finish", TargetRowID: node, TargetDate: "finish", OffsetWorkdays: 4}
	edges := []recordPlanScheduleEdge{{From: fixed, To: node, Rule: rule}}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: "2026-12-07", FixedRowIDs: []string{fixed, task}}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: node, TaskRowID: task}}
	items, err := planRecordScheduleWithContainment(t.Context(), defaultTenantWorkCalendar(), rows, edges, input, pairs)
	if err != nil {
		t.Fatal(err)
	}
	if got := items[1]; !got.Schedule.Equal(&planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-11"}) || got.Workdays != 4 ||
		got.Reason != "node_task_containment" || !slices.Equal(got.RelatedRowIDs, []string{task}) {
		t.Fatalf("the independently fixed Friday finish should cover Tuesday's child without extending to Monday: %+v", got)
	}
}

func TestRecordPlanScheduleWithContainmentIsolatesFixedConflictRecovery(t *testing.T) {
	const anchorDay, taskDay, finishDay = "2026-12-07", "2026-12-08", "2026-12-11"
	const markerA, nodeA, taskA = "node:root:kickoff-a", "node:root:review-a", "record:proof-a"
	const markerB, nodeB, taskB = "node:root:kickoff-b", "node:root:review-b", "record:proof-b"
	rows := []planningbiz.RecordPlanRow{
		{ID: markerB, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: anchorDay, DueDate: anchorDay}},
		{ID: markerA, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: anchorDay, DueDate: anchorDay}},
		{ID: nodeA, Kind: "node"},
		{ID: nodeB, Kind: "node"},
		{ID: taskB, Kind: "task"},
		{ID: taskA, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: taskDay, DueDate: taskDay}},
	}
	var edges []recordPlanScheduleEdge
	for _, group := range [][3]string{{markerA, nodeA, taskA}, {markerB, nodeB, taskB}} {
		marker, node, task := group[0], group[1], group[2]
		edges = append(edges,
			recordPlanScheduleEdge{From: marker, To: node, Rule: &planningbiz.RecordPlanDateRule{
				SourceRowID: marker, SourceDate: "finish", TargetRowID: node, TargetDate: "finish", OffsetWorkdays: 4}},
			recordPlanScheduleEdge{From: node, To: task, Rule: &planningbiz.RecordPlanDateRule{
				SourceRowID: node, SourceDate: "start", TargetRowID: task, TargetDate: "start"}})
	}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: anchorDay, FixedRowIDs: []string{markerA, markerB, taskA},
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: taskB, Workdays: 1}}}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: nodeA, TaskRowID: taskA}, {NodeRowID: nodeB, TaskRowID: taskB}}
	calendar := defaultTenantWorkCalendar()
	_, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, nil)
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
	items, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, pairs)
	if err != nil {
		t.Fatal(err)
	}
	for index, item := range items {
		if item.RowID != rows[index].ID {
			t.Fatalf("grouped recovery must preserve original row order: %+v", items)
		}
	}
	if !items[2].Schedule.Equal(&planningbiz.Schedule{StartDate: taskDay, DueDate: finishDay}) || !items[5].Schedule.Equal(rows[5].Schedule) ||
		!items[3].Schedule.Equal(&planningbiz.Schedule{StartDate: finishDay, DueDate: finishDay}) || !items[4].Schedule.Equal(&items[3].Schedule) || items[3].Reason != "" {
		t.Fatalf("recovery should widen review A and preserve review B and its child: %+v", items)
	}
}

func TestRecordPlanScheduleWithContainmentIsolatesSelectedEnvelopeRecovery(t *testing.T) {
	const anchorDay, dueDay, friday = "2026-12-07", "2026-12-08", "2026-12-11"
	const nodeA, taskA = "node:root:review-a", "record:proof-a"
	const nodeB, taskB = "node:root:review-b", "record:proof-b"
	const markerC, nodeC, taskC = "node:root:kickoff-c", "node:root:review-c", "record:proof-c"
	rows := []planningbiz.RecordPlanRow{
		{ID: nodeA, Kind: "node"},
		{ID: taskA, Kind: "task"},
		{ID: nodeB, Kind: "node"},
		{ID: taskB, Kind: "task", Schedule: &planningbiz.Schedule{StartDate: anchorDay, DueDate: anchorDay}},
		{ID: markerC, Kind: "node", Schedule: &planningbiz.Schedule{StartDate: anchorDay, DueDate: anchorDay}},
		{ID: nodeC, Kind: "node"},
		{ID: taskC, Kind: "task"},
	}
	edges := []recordPlanScheduleEdge{{From: nodeA, To: nodeB, Kind: taskDependencyFinishToFinish}}
	for _, rule := range []planningbiz.RecordPlanDateRule{
		{SourceRowID: nodeB, SourceDate: "start", TargetRowID: taskB, TargetDate: "start"},
		{SourceRowID: markerC, SourceDate: "finish", TargetRowID: nodeC, TargetDate: "finish", OffsetWorkdays: 4},
		{SourceRowID: nodeC, SourceDate: "start", TargetRowID: taskC, TargetDate: "start"},
	} {
		edges = append(edges, recordPlanScheduleEdge{From: rule.SourceRowID, To: rule.TargetRowID, Rule: &rule})
	}
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: anchorDay, FixedRowIDs: []string{taskB, markerC},
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: taskA, Workdays: 2}}}
	pairs := []recordPlanAutoContainmentPair{{NodeRowID: nodeA, TaskRowID: taskA}, {NodeRowID: nodeB, TaskRowID: taskB},
		{NodeRowID: nodeC, TaskRowID: taskC}}
	calendar := defaultTenantWorkCalendar()
	ordinary, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, nil)
	if err != nil || !ordinary[2].Schedule.Equal(rows[3].Schedule) || ordinary[0].Schedule.DueDate != anchorDay {
		t.Fatalf("ordinary planning should succeed and only miss review A's task range: %+v, %v", ordinary, err)
	}
	_, err = planRecordScheduleEnvelopes(t.Context(), calendar, rows, edges, input, pairs, map[string]bool{nodeA: true})
	requirePlanScheduleError(t, err, "record_plan_schedule_fixed_conflict")
	items, err := planRecordScheduleWithContainment(t.Context(), calendar, rows, edges, input, pairs)
	if err != nil {
		t.Fatal(err)
	}
	span := &planningbiz.Schedule{StartDate: anchorDay, DueDate: dueDay}
	if !items[0].Schedule.Equal(span) || !items[2].Schedule.Equal(span) || !items[3].Schedule.Equal(rows[3].Schedule) ||
		!items[5].Schedule.Equal(&planningbiz.Schedule{StartDate: friday, DueDate: friday}) || !items[6].Schedule.Equal(&items[5].Schedule) {
		t.Fatalf("recovery should widen both connected reviews and preserve review C and its child: %+v", items)
	}
}
