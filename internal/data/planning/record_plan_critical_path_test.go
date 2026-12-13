package planning

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestComputeRecordPlanCriticalPathCases(t *testing.T) {
	ctx := t.Context()
	eval := newWorkCalendarEvaluator(defaultTenantWorkCalendar())

	t.Run("multiple critical paths and slack path with FS and FF", func(t *testing.T) {
		rows := []planningbiz.RecordPlanRow{
			{ID: "A1", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"}},
			{ID: "A2", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-03", DueDate: "2026-06-05"}},
			{ID: "B1", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-05"}},
			{ID: "B2", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-04", DueDate: "2026-06-05"}},
			{ID: "C1", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-01"}},
			{ID: "C2", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-03"}},
			{ID: "U", Kind: "task"},
		}
		edges := []recordPlanScheduleEdge{
			{From: "A1", To: "A2", Kind: taskDependencyFinishToStart},
			{From: "B1", To: "B2", Kind: taskDependencyFinishToFinish},
			{From: "C1", To: "C2", Kind: taskDependencyFinishToStart},
		}
		summary, err := computeRecordPlanCriticalPath(ctx, eval, rows, edges, nil, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.ProjectEndDate != "2026-06-05" || summary.CriticalRowCount != 4 || summary.Partial {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		byID := indexBy(rows, func(r planningbiz.RecordPlanRow) string { return r.ID })
		for _, id := range []string{"A1", "A2", "B1", "B2"} {
			cp := byID[id].CriticalPath
			if cp == nil || !cp.Critical || cp.TotalFloatWorkdays == nil || *cp.TotalFloatWorkdays != 0 {
				t.Errorf("expected %s critical with float 0, got %+v", id, cp)
			}
		}
		for _, id := range []string{"C1", "C2"} {
			cp := byID[id].CriticalPath
			if cp == nil || cp.Critical || cp.TotalFloatWorkdays == nil || *cp.TotalFloatWorkdays != 2 {
				t.Errorf("expected %s non-critical with float 2, got %+v", id, cp)
			}
		}
		if cp := byID["U"].CriticalPath; cp == nil || !cp.Skipped || cp.Critical || cp.TotalFloatWorkdays != nil {
			t.Errorf("expected U skipped, got %+v", cp)
		}
		wantEdges := []planningmodel.RecordPlanCriticalEdge{
			{PredecessorID: "A1", SuccessorID: "A2", Kind: taskDependencyFinishToStart},
			{PredecessorID: "B1", SuccessorID: "B2", Kind: taskDependencyFinishToFinish},
		}
		if !slices.Equal(summary.CriticalEdges, wantEdges) {
			t.Fatalf("critical edges = %+v, want %+v", summary.CriticalEdges, wantEdges)
		}
	})

	t.Run("completed row uses actual end date and is never critical", func(t *testing.T) {
		actualEnd := time.Date(2026, 6, 3, 15, 0, 0, 0, time.UTC)
		rows := []planningbiz.RecordPlanRow{
			{ID: "N1", Kind: "node", Status: workitemmodel.NodeCompleted, Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"}, ActualEndAt: &actualEnd},
			{ID: "N2", Kind: "node", Status: workitemmodel.NodeActive, Schedule: &planningbiz.Schedule{StartDate: "2026-06-03", DueDate: "2026-06-04"}},
		}
		edges := []recordPlanScheduleEdge{
			{From: "N1", To: "N2", Kind: taskDependencyFinishToStart},
		}
		summary, err := computeRecordPlanCriticalPath(ctx, eval, rows, edges, nil, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rows[0].CriticalPath.Critical {
			t.Fatalf("completed row N1 must not be critical: %+v", rows[0].CriticalPath)
		}
		if !rows[1].CriticalPath.Critical || *rows[1].CriticalPath.TotalFloatWorkdays != -1 {
			t.Fatalf("expected N2 critical with -1 float, got %+v", rows[1].CriticalPath)
		}
		if summary.CriticalRowCount != 1 || len(summary.CriticalEdges) != 0 {
			t.Fatalf("expected 1 critical row and 0 critical edges, got %+v", summary)
		}
	})

	t.Run("cycle returns 409 plan_dependency_cycle with visible rowIds", func(t *testing.T) {
		rows := []planningbiz.RecordPlanRow{
			{ID: "T1", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"}},
			{ID: "T2", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-03", DueDate: "2026-06-04"}},
			{ID: "T3", Kind: "task", Schedule: &planningbiz.Schedule{StartDate: "2026-06-05", DueDate: "2026-06-05"}},
		}
		edges := []recordPlanScheduleEdge{
			{From: "T1", To: "T2", Kind: taskDependencyFinishToStart},
			{From: "T2", To: "T3", Kind: taskDependencyFinishToStart},
			{From: "T3", To: "T1", Kind: taskDependencyFinishToStart},
		}
		_, err := computeRecordPlanCriticalPath(ctx, eval, rows, edges, nil, false)
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Status != http.StatusConflict || domain.Code != "plan_dependency_cycle" {
			t.Fatalf("expected 409 plan_dependency_cycle, got %v", err)
		}
		details, ok := domain.Details.(map[string]any)
		if !ok {
			t.Fatalf("expected details map, got %#v", domain.Details)
		}
		cycleIDs, ok := details["rowIds"].([]string)
		if !ok || len(cycleIDs) != 3 {
			t.Fatalf("expected 3 cycle rowIds, got %#v", details["rowIds"])
		}
	})

	t.Run("2000 rows finishes well under 200ms", func(t *testing.T) {
		rows, edges := makeSyntheticCriticalPathGraph(2000)
		started := time.Now()
		summary, err := computeRecordPlanCriticalPath(ctx, eval, rows, edges, nil, false)
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("2000-row CPM failed: %v", err)
		}
		if summary.CriticalRowCount == 0 || len(summary.CriticalEdges) == 0 {
			t.Fatalf("expected non-empty critical path on 2000-row graph, got %+v", summary)
		}
		if elapsed > 200*time.Millisecond {
			t.Fatalf("2000-row CPM took %v, exceeds 200ms budget", elapsed)
		}
	})
}

func makeSyntheticCriticalPathGraph(n int) ([]planningbiz.RecordPlanRow, []recordPlanScheduleEdge) {
	rows := make([]planningbiz.RecordPlanRow, n)
	edges := make([]recordPlanScheduleEdge, 0, n*2)
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		start := base.AddDate(0, 0, (i%20)*2)
		due := start.AddDate(0, 0, 1)
		rows[i] = planningbiz.RecordPlanRow{
			ID:       fmt.Sprintf("record:%04d", i),
			Kind:     "task",
			Schedule: &planningbiz.Schedule{StartDate: start.Format(time.DateOnly), DueDate: due.Format(time.DateOnly)},
		}
		if i > 0 && i%20 != 0 {
			edges = append(edges, recordPlanScheduleEdge{
				From: rows[i-1].ID,
				To:   rows[i].ID,
				Kind: taskDependencyFinishToStart,
			})
		}
		if i >= 20 && i%5 == 0 {
			edges = append(edges, recordPlanScheduleEdge{
				From: rows[i-20].ID,
				To:   rows[i].ID,
				Kind: taskDependencyFinishToFinish,
			})
		}
	}
	return rows, edges
}

func BenchmarkRecordPlanCriticalPath2000Rows(b *testing.B) {
	eval := newWorkCalendarEvaluator(defaultTenantWorkCalendar())
	baseRows, edges := makeSyntheticCriticalPathGraph(2000)
	rows := make([]planningbiz.RecordPlanRow, len(baseRows))
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(rows, baseRows)
		if _, err := computeRecordPlanCriticalPath(ctx, eval, rows, edges, nil, false); err != nil {
			b.Fatal(err)
		}
	}
}
