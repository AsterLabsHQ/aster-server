package workitem

import "testing"

func TestRecordBatchLifecycleReportsDependencyCycle(t *testing.T) {
	workflow := defaultWorkflow()
	changes := map[string]Record{
		"owner": {ID: "owner", Workflow: workflow, Status: "in_progress", PredecessorIDs: []string{"task"}},
		"task":  {ID: "task", Workflow: workflow, Status: "in_progress", OwnerID: "owner"},
	}
	svc := NewService(nil, RecordWriteCollaborators{})
	for _, archived := range []bool{false, true} {
		plan := recordBatchLifecyclePlan{
			changes: changes,
			preview: RecordBatchLifecyclePreview{Items: []RecordBatchLifecyclePreviewItem{
				{ID: "owner", Allowed: true}, {ID: "task", Allowed: true},
			}},
		}
		if err := svc.planRecordLifecycleOrder(t.Context(), recordAccess{}, &plan, archived); err != nil {
			t.Fatal(err)
		}
		if plan.blocked == nil || len(plan.preview.ExecutionOrder) != 0 {
			t.Fatalf("cycle was allowed for archive=%v: %+v", archived, plan.preview)
		}
		for _, item := range plan.preview.Items {
			if item.Allowed || item.WillChange || item.Code != "record_batch_lifecycle_dependency_cycle" {
				t.Fatalf("cycle not reported for selected row: %+v", item)
			}
		}
	}
}
