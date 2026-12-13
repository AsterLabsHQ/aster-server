package planning

import (
	"errors"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordPlanScheduleOrdinaryUndoFenceCompatibility(t *testing.T) {
	snapshot := recordPlanScheduleSnapshot{calendar: planningbiz.TenantWorkCalendar{Revision: 3}}
	fence, err := snapshot.undoFence(9, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Ordinary applications saved before node coverage used the fence without a containment field.
	const storedFence = "21182ce630c4e2f513debdecd3a0208f1f8b18500cb6b6680356b10cf37d4ebf"
	if fence != storedFence {
		t.Fatalf("ordinary undo fence changed: %s", fence)
	}
}

func TestRecordPlanScheduleBatchUndoFencesIncidentCoverage(t *testing.T) {
	const nodeID = "node:" + planFixtureRecordRoot + ":intake"
	const unchangedTaskID = "record:" + planFixtureRecordTask
	active := recordPlanAutoContainmentPair{NodeRowID: nodeID, TaskRowID: unchangedTaskID}
	links := recordPlanAutoContainment{WorkflowID: "flow", WorkflowRevision: 2, WorkflowEpoch: 4,
		Pairs: []recordPlanAutoContainmentPair{active}}
	currentDate := "2026-12-08"
	snapshot := recordPlanScheduleSnapshot{autoContainment: &links,
		rows: []planningbiz.RecordPlanRow{{ID: unchangedTaskID, RecordRevision: 1, Schedule: &planningbiz.Schedule{StartDate: currentDate}}}}
	changes := []recordPlanScheduleAppliedChange{{RowID: nodeID}}
	fence, err := snapshot.undoFence(3, changes)
	if err != nil {
		t.Fatal(err)
	}
	links.Pairs = append(links.Pairs, recordPlanAutoContainmentPair{
		NodeRowID: "node:" + planFixtureRecordRoot + ":independent", TaskRowID: "record:" + planFixtureRecordOther})
	withUnrelated, err := snapshot.undoFence(3, changes)
	if err != nil || withUnrelated != fence {
		t.Fatalf("disjoint coverage changed the undo fence: %s, %v", withUnrelated, err)
	}
	changed := indexBy(changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID })
	if ids := snapshot.autoContainmentNodeIDs(changed); !slices.Equal(ids, []string{"intake"}) {
		t.Fatalf("disjoint coverage required an unrelated node grant: %v", ids)
	}
	snapshot.rows[0].RecordRevision++
	withRevision, err := snapshot.undoFence(3, changes)
	if err != nil || withRevision == fence {
		t.Fatalf("changed task revision did not invalidate the incident fence: %s, %v", withRevision, err)
	}
}

func TestRecordPlanScheduleSingleChangeUndoFencesSelectedUnchangedMembers(t *testing.T) {
	const origin = "record:origin"
	const node = "node:root:intake"
	const child = "record:child"
	snapshot := recordPlanScheduleSnapshot{
		changeContainment: &recordPlanScheduleChangeContainment{RowID: origin, Direction: "forward"},
		rows: []planningbiz.RecordPlanRow{
			{ID: node, Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-10"}},
			{ID: child, RecordRevision: 2, Schedule: &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}},
		},
	}
	changes := []recordPlanScheduleAppliedChange{{RowID: origin, RecordRevision: 3}}
	empty, err := snapshot.undoFence(9, changes)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.autoContainment = &recordPlanAutoContainment{WorkflowID: "flow", WorkflowRevision: 4, WorkflowEpoch: 2,
		Pairs: []recordPlanAutoContainmentPair{{NodeRowID: node, TaskRowID: child}}}
	withBinding, err := snapshot.undoFence(9, changes)
	if err != nil || withBinding == empty {
		t.Fatalf("new selected membership must invalidate the undo fence: %s, %v", withBinding, err)
	}
	snapshot.changeContainment = nil
	legacy, err := snapshot.undoFence(9, changes)
	if err != nil || legacy != empty {
		t.Fatalf("legacy receipts still use incident coverage only: %s, %v", legacy, err)
	}
}

func TestRecordPlanScheduleNodeContainmentUndoFence(t *testing.T) {
	const rowID = "node:root:intake"
	before := &planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-10"}
	after := &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-10"}
	rows := map[string]planningbiz.RecordPlanRow{rowID: {ID: rowID, Kind: "node", Schedule: after}}
	changes := []recordPlanScheduleAppliedChange{{RowID: rowID, Before: before, After: after}}
	containment := recordPlanNodeContainment{
		NodeID: "intake", WorkflowID: "delivery-flow", WorkflowRevision: 2, WorkflowEpoch: 3,
		Tasks: []recordPlanNodeContainmentTask{{ID: "task", Revision: 1, StartDate: "2026-12-07", DueDate: "2026-12-09"}},
	}
	snapshot := recordPlanScheduleSnapshot{containment: &containment}
	fence, err := snapshot.undoFence(9, changes)
	if err != nil {
		t.Fatal(err)
	}
	receipt := recordPlanScheduleApplicationReceipt{ContainNodeID: "intake", Fence: fence, Changes: changes}
	items, err := snapshot.undoItems(9, receipt, rows)
	if err != nil || len(items) != 1 || items[0].RowID != rowID || !items[0].Changed || !items[0].Schedule.Equal(before) {
		t.Fatalf("unchanged containment did not allow an exact undo: items=%+v err=%v", items, err)
	}
	t.Run("changed binding", func(t *testing.T) {
		snapshot := snapshot
		changed := containment
		changed.Tasks = nil
		snapshot.containment = &changed
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("changed date", func(t *testing.T) {
		snapshot := snapshot
		changed := containment
		child := changed.Tasks[0]
		child.DueDate = "2026-12-11"
		changed.Tasks = []recordPlanNodeContainmentTask{child}
		snapshot.containment = &changed
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("revisited workflow", func(t *testing.T) {
		snapshot := snapshot
		changed := containment
		changed.WorkflowEpoch++
		snapshot.containment = &changed
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
}

func TestRecordPlanScheduleMilestoneUndoFencesPostApplyMembership(t *testing.T) {
	const anchorID = "node:root:review"
	const ownerTaskID = "record:task"
	const boundaryID = "record:fixed"
	anchor := &planningbiz.Schedule{DueDate: "2026-12-10"}
	before := &planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-04"}
	after := &planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-10"}
	changes := []recordPlanScheduleAppliedChange{{RowID: ownerTaskID, Before: before, After: after, RecordRevision: 8}}
	prior := recordPlanNodeContainment{NodeID: "review", WorkflowID: "flow", WorkflowRevision: 2, WorkflowEpoch: 3,
		Tasks: []recordPlanNodeContainmentTask{{ID: "task", Revision: 7, StartDate: before.StartDate, DueDate: before.DueDate}}}
	preApply := recordPlanScheduleSnapshot{root: workitemmodel.Record{ID: "root"}, settings: planningbiz.RecordPlanSettings{Revision: 4},
		calendar: planningbiz.TenantWorkCalendar{Revision: 1}, milestone: &prior,
		rows: []planningbiz.RecordPlanRow{
			{ID: anchorID, Kind: "node", IsMilestone: true, Schedule: anchor},
			{ID: ownerTaskID, Kind: "task", Schedule: before, RecordRevision: 7},
			{ID: boundaryID, Kind: "task", Schedule: &planningbiz.Schedule{DueDate: "2026-12-03"}},
		}, edges: []recordPlanScheduleEdge{{From: boundaryID, To: ownerTaskID, Kind: taskDependencyFinishToStart}}}
	saved := preApply
	saved.milestone = recordPlanScheduleAppliedMilestone(preApply.milestone, indexBy(changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID }))
	if preApply.milestone.Tasks[0].Revision != 7 || preApply.milestone.Tasks[0].DueDate != before.DueDate {
		t.Fatal("receipt must not mutate the preview membership")
	}
	fence, err := saved.undoFence(9, changes)
	if err != nil {
		t.Fatal(err)
	}
	resultRevision := int64(4)
	receipt := recordPlanScheduleApplicationReceipt{MilestoneNodeID: "review", PlanRevision: &resultRevision, Fence: fence, Changes: changes}
	live := saved
	live.rows = slices.Clone(saved.rows)
	live.rows[1].Schedule, live.rows[1].RecordRevision = after, changes[0].RecordRevision
	rows := indexBy(live.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	items, err := live.undoItems(9, receipt, rows)
	if err != nil || len(items) != 1 || !items[0].Schedule.Equal(before) {
		t.Fatalf("original post-apply schedule must be reversible: items=%+v err=%v", items, err)
	}
	t.Run("anchor date", func(t *testing.T) {
		snapshot := live
		snapshot.rows = slices.Clone(live.rows)
		snapshot.rows[0].Schedule = &planningbiz.Schedule{DueDate: "2026-12-11"}
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("task membership", func(t *testing.T) {
		snapshot := live
		newMilestone := *live.milestone
		newMilestone.Tasks = nil
		snapshot.milestone = &newMilestone
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("replacement task", func(t *testing.T) {
		snapshot := live
		newMilestone := *live.milestone
		newMilestone.Tasks = slices.Clone(newMilestone.Tasks)
		newMilestone.Tasks[0].ID = "replacement-task"
		snapshot.milestone = &newMilestone
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("calendar", func(t *testing.T) {
		snapshot := live
		snapshot.calendar.Revision++
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("fixed boundary", func(t *testing.T) {
		snapshot := live
		snapshot.rows = slices.Clone(live.rows)
		snapshot.rows[2].Schedule = &planningbiz.Schedule{DueDate: "2026-12-02"}
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
	t.Run("anchor changed and restored", func(t *testing.T) {
		snapshot := live
		snapshot.settings.Revision += 2
		requireStaleNodeContainmentUndoFence(t, snapshot, receipt, rows)
	})
}

func TestRecordPlanScheduleMilestoneUndoFencesOnlySelectedDeadlineBindings(t *testing.T) {
	const selected = "record:selected"
	const boundary = "node:root:release"
	snapshot := recordPlanScheduleSnapshot{root: workitemmodel.Record{ID: "root"},
		otherMilestones: []*recordPlanNodeContainment{{NodeID: "release", WorkflowID: "flow", WorkflowRevision: 2,
			Tasks: []recordPlanNodeContainmentTask{
				{ID: "selected", Revision: 1, DueDate: "2026-12-08"},
				{ID: "unrelated", Revision: 1, DueDate: "2026-12-09"},
			}}},
		milestoneBoundaryTasks: map[string]bool{selected: true},
		rows:                   []planningbiz.RecordPlanRow{{ID: boundary, Kind: "node", IsMilestone: true, Schedule: &planningbiz.Schedule{DueDate: "2026-12-11"}}}}
	changes := []recordPlanScheduleAppliedChange{{RowID: selected, After: &planningbiz.Schedule{DueDate: "2026-12-10"}, RecordRevision: 2}}
	changed := indexBy(changes, func(change recordPlanScheduleAppliedChange) string { return change.RowID })
	snapshot.otherMilestones[0] = recordPlanScheduleAppliedMilestone(snapshot.otherMilestones[0], changed)
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	fences := snapshot.milestoneBoundaryUndoFences(rows)
	if len(fences) != 1 || fences[0].DueDate != "2026-12-11" || fences[0].Membership.NodeID != "release" ||
		len(fences[0].Membership.Tasks) != 1 || fences[0].Membership.Tasks[0].Revision != 2 || fences[0].Membership.Tasks[0].DueDate != "2026-12-10" {
		t.Fatalf("unexpected deadline fence: %+v", fences)
	}
	fence, err := snapshot.undoFence(3, changes)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.otherMilestones[0].Tasks[1].Revision++
	unchanged, err := snapshot.undoFence(3, changes)
	if err != nil || unchanged != fence {
		t.Fatalf("an unrelated task changed the deadline fence: %v", err)
	}
	snapshot.otherMilestones[0].Tasks = snapshot.otherMilestones[0].Tasks[1:]
	now, err := snapshot.undoFence(3, changes)
	if err != nil || now == fence {
		t.Fatalf("a removed selected binding did not change the deadline fence: %v", err)
	}
}

func requireStaleNodeContainmentUndoFence(t *testing.T, snapshot recordPlanScheduleSnapshot, receipt recordPlanScheduleApplicationReceipt, rows map[string]planningbiz.RecordPlanRow) {
	t.Helper()
	items, err := snapshot.undoItems(9, receipt, rows)
	var domain *errs.Error
	if len(items) != 0 || !errors.As(err, &domain) || domain.Code != "stale_record_plan_schedule_application" {
		t.Fatalf("expected a stale containment receipt with no changes: items=%+v err=%v", items, err)
	}
}
