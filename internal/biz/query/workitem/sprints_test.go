package workitem

import (
	"testing"
	"time"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestPlannedSprintReport(t *testing.T) {
	minutes := 12
	var report SprintReport
	report.AddPlannedItem(SprintReportItem{ID: "a", StatusCategory: "todo"})
	report.AddPlannedItem(SprintReportItem{ID: "b", StatusCategory: "terminated", EstimateMinutes: &minutes})
	report.AddPlannedItem(SprintReportItem{ID: "c", StatusCategory: "done", EstimateMinutes: &minutes})
	if report.Committed != (SprintScopeTotals{ItemCount: 2, EstimateMinutes: 12}) ||
		report.Incomplete != (SprintScopeTotals{ItemCount: 1}) ||
		report.Completed != (SprintScopeTotals{ItemCount: 1, EstimateMinutes: 12}) {
		t.Fatalf("planned totals = %+v", report)
	}
	if len(report.Items) != 3 || report.Items[0].EstimateMinutes != nil || report.Items[1].Scope != "initial" || !report.Items[2].Completed {
		t.Fatalf("planned items = %+v", report.Items)
	}
	for range workitemmodel.MaxSprintScopeItems {
		report.AddPlannedItem(SprintReportItem{StatusCategory: "todo"})
	}
	if len(report.Items) != workitemmodel.MaxSprintScopeItems || report.Sprint.ItemCount != workitemmodel.MaxSprintScopeItems+2 {
		t.Fatalf("details = %d, total = %d", len(report.Items), report.Sprint.ItemCount)
	}
}

func TestRecordedSprintReport(t *testing.T) {
	initial, readded, live, final := 10, 20, 30, 40
	removed := time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC)
	done := "done"
	entries := []SprintScopeEntry{
		{Item: SprintReportItem{ID: "a", RemovedAt: &removed}, Initial: true, EntryEstimateMinutes: &initial},
		{Item: SprintReportItem{ID: "a", StatusCategory: "todo", EstimateMinutes: &live}, EntryEstimateMinutes: &readded, FinalCategory: &done, FinalEstimateMinutes: &final},
		{Item: SprintReportItem{ID: "b", RemovedAt: &removed}, Initial: true, EntryEstimateMinutes: &initial},
		{Item: SprintReportItem{ID: "b", StatusCategory: "done", RemovedAt: &removed}, EntryEstimateMinutes: &readded},
		{Item: SprintReportItem{ID: "c", RemovedAt: &removed}, EntryEstimateMinutes: &initial},
		{Item: SprintReportItem{ID: "c", StatusCategory: "todo", EstimateMinutes: &live}, EntryEstimateMinutes: &readded, FinalCategory: &done},
		{Item: SprintReportItem{ID: "d", StatusCategory: "terminated", EstimateMinutes: &live}},
		{Item: SprintReportItem{ID: "e", StatusCategory: "todo", EstimateMinutes: &live}},
	}
	report := SprintReport{Sprint: SprintSummary{State: SprintStateCompleted}}
	report.AddRecordedItems(entries)
	if report.Committed != (SprintScopeTotals{ItemCount: 2, EstimateMinutes: 20}) ||
		report.Added != (SprintScopeTotals{ItemCount: 3, EstimateMinutes: 20}) ||
		report.Removed != (SprintScopeTotals{ItemCount: 1, EstimateMinutes: 10}) ||
		report.Completed != (SprintScopeTotals{ItemCount: 2, EstimateMinutes: 40}) ||
		report.Incomplete != (SprintScopeTotals{ItemCount: 1, EstimateMinutes: 30}) {
		t.Fatalf("recorded totals = %+v", report)
	}
	if report.Sprint.ItemCount != 3 || report.Sprint.EstimateMinutes != 70 ||
		report.Sprint.CompletedItemCount != 2 || report.Sprint.CompletedEstimateMinutes != 40 {
		t.Fatalf("sprint totals = %+v", report.Sprint)
	}
	if len(report.Items) != 5 || report.Items[0].Scope != "initial" || !report.Items[0].Completed ||
		report.Items[1].Scope != "removed" || report.Items[1].Completed || report.Items[1].EstimateMinutes == nil || *report.Items[1].EstimateMinutes != readded ||
		report.Items[2].Scope != "added" || report.Items[2].EstimateMinutes != nil || !report.Items[2].Completed {
		t.Fatalf("recorded items = %+v", report.Items)
	}

	active := SprintReport{Sprint: SprintSummary{State: SprintStateActive}}
	active.AddRecordedItems(entries)
	if active.Sprint.ItemCount != 3 || active.Sprint.EstimateMinutes != 90 || active.Completed.ItemCount != 0 {
		t.Fatalf("active sprint must use live values: %+v", active)
	}
}

func TestRecordedSprintReportUsesSprintStart(t *testing.T) {
	closed := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
	started := closed.AddDate(0, 0, -5)
	early := closed.AddDate(0, 0, -3)
	late := closed.AddDate(0, 0, -1)
	report := SprintReport{Sprint: SprintSummary{State: SprintStateCompleted, StartedAt: &started, CompletedAt: &closed}}
	report.AddRecordedItems([]SprintScopeEntry{
		{AddedAt: late, Item: SprintReportItem{ID: "a"}},
		{AddedAt: early, Item: SprintReportItem{ID: "b", RemovedAt: &late}},
	})
	if report.Sprint.StartedAt == nil || !report.Sprint.StartedAt.Equal(started) || report.Committed.ItemCount != 0 {
		t.Fatalf("reported start = %+v, committed = %+v", report.Sprint, report.Committed)
	}
}
