package planning

import (
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestComputeRecordPlanBaselineComparison(t *testing.T) {
	eval := newWorkCalendarEvaluator(defaultTenantWorkCalendar())
	est120, est180 := 120, 180
	baseRows := []RecordPlanBaselineRow{
		// Delayed row: Fri 2026-06-05 -> Tue 2026-06-09 (+2 workdays: Mon 06-08, Tue 06-09), start Mon 06-01 -> Tue 06-02 (+1)
		{ID: "delayed", Kind: "task", RecordID: "r1", Title: "延迟任务", Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-05", EstimateMinutes: &est120}, AssigneeIDs: []string{"zhou"}},
		// Ahead row: Wed 06-03..Fri 06-05 -> Tue 06-02..Thu 06-04 (-1 start, -1 due, 0 duration)
		{ID: "ahead", Kind: "node", RecordID: "r0", NodeID: "build", Title: "提前节点", Schedule: &planningbiz.Schedule{StartDate: "2026-06-03", DueDate: "2026-06-05"}, AssigneeIDs: []string{"chen"}},
		// Unchanged row
		{ID: "same", Kind: "milestone", RecordID: "r0", MilestoneID: "m1", Title: "里程碑", Schedule: &planningbiz.Schedule{StartDate: "2026-06-05", DueDate: "2026-06-05"}},
		// Removed row
		{ID: "removed", Kind: "task", RecordID: "r2", Title: "已移除任务", Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"}},
	}
	targetRows := []RecordPlanBaselineRow{
		{ID: "delayed", Kind: "task", RecordID: "r1", Title: "延迟任务", Schedule: &planningbiz.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-09", EstimateMinutes: &est180}, AssigneeIDs: []string{"zhou", "lin"}},
		{ID: "ahead", Kind: "node", RecordID: "r0", NodeID: "build", Title: "提前节点", Schedule: &planningbiz.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-04"}, AssigneeIDs: []string{"chen"}},
		{ID: "same", Kind: "milestone", RecordID: "r0", MilestoneID: "m1", Title: "里程碑", Schedule: &planningbiz.Schedule{StartDate: "2026-06-05", DueDate: "2026-06-05"}},
		{ID: "added", Kind: "task", RecordID: "r3", Title: "新增任务", Schedule: &planningbiz.Schedule{StartDate: "2026-06-04", DueDate: "2026-06-05"}},
	}

	summary, rows := computeRecordPlanBaselineComparison(eval, baseRows, targetRows, planningbiz.CompareRecordPlanBaselinesInput{})
	if summary.DelayedRowCount != 1 || summary.AheadRowCount != 1 || summary.AddedRowCount != 1 ||
		summary.RemovedRowCount != 1 || summary.ChangedRowCount != 2 || summary.UnchangedRowCount != 1 {
		t.Fatalf("unexpected summary counts: %+v", summary)
	}
	if summary.BaseProjectEndDate != "2026-06-05" || summary.TargetProjectEndDate != "2026-06-09" ||
		summary.ProjectEndVarianceWorkdays == nil || *summary.ProjectEndVarianceWorkdays != 2 {
		t.Fatalf("unexpected project end variance: %+v", summary)
	}
	byID := indexBy(rows, func(r RecordPlanBaselineCompareRow) string { return r.ID })
	d := byID["delayed"]
	if d.Status != "changed" || *d.StartVarianceWorkdays != 1 || *d.DueVarianceWorkdays != 2 ||
		*d.DurationVarianceWorkdays != 1 || *d.EstimateMinutesDelta != 60 || !d.AssigneesChanged {
		t.Fatalf("unexpected delayed row diff: %+v", d)
	}
	a := byID["ahead"]
	if a.Status != "changed" || *a.StartVarianceWorkdays != -1 || *a.DueVarianceWorkdays != -1 ||
		*a.DurationVarianceWorkdays != 0 || a.AssigneesChanged {
		t.Fatalf("unexpected ahead row diff: %+v", a)
	}
	if byID["same"].Status != "unchanged" || byID["added"].Status != "added" || byID["removed"].Status != "removed" {
		t.Fatalf("unexpected row statuses: same=%s added=%s removed=%s", byID["same"].Status, byID["added"].Status, byID["removed"].Status)
	}

	// Verify filters: changedOnly, minVarianceWorkdays=2, rowKinds=["task"].
	min2 := 2
	_, filtered := computeRecordPlanBaselineComparison(eval, baseRows, targetRows, planningbiz.CompareRecordPlanBaselinesInput{
		ChangedOnly:         true,
		MinVarianceWorkdays: &min2,
		RowKinds:            []string{"task"},
	})
	if len(filtered) != 1 || filtered[0].ID != "delayed" {
		t.Fatalf("expected only 'delayed' after filters, got %+v", filtered)
	}
}
