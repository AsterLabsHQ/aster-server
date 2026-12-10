package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossProjectFinishWakesDeliverableAutomaticNodeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目交付验收")
	must(t, err)
	statuses := []store.WorkflowStatus{
		{ID: "todo", Name: "待办", Category: "todo"}, {ID: "active", Name: "进行中", Category: "in_progress"},
		{ID: "done", Name: "完成", Category: "done"},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "review", Key: "review", Name: "验收", DefaultWorkflowID: "review-flow", WorkflowIDs: []string{"review-flow"}},
			{ID: "proof", Key: "proof", Name: "交付物"}, {ID: "task", Key: "task", Name: "任务", IsTask: true},
		}, Workflows: []store.ProjectWorkflow{{ID: "review-flow", Key: "review-flow", Name: "验收流程", InitialStatusID: "todo", Statuses: statuses,
			NodeFlow: &store.ProjectNodeFlow{StartNodeID: "verify", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []store.ProjectWorkflowNode{{ID: "verify", Name: "验证", Completion: "automatic", AutoCompleteOnDeliverables: true,
					PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{
						{ID: "acceptance-proof", TargetTypeID: "proof", Title: "验收材料", RequireCompletion: true},
					}}}}},
		}},
	})
	project := func(name string) store.Project {
		t.Helper()
		result, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return result
	}
	upstream, downstream := project("外部部署"), project("下游验收")
	create := func(projectID, typeID string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: typeID, Title: typeID}, "")
		must(t, err)
		return record
	}
	advance := func(projectID string, record store.Record, status string) store.Record {
		t.Helper()
		result, err := updateRecordForTest(repo, ctx, admin, projectID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return result
	}
	remote := advance(upstream.ID, create(upstream.ID, "task"), "in_progress")
	root := create(downstream.ID, "review")
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, downstream.ID, root.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + root.ID + ":verify", Revision: planActivityRevisionFixture(t, repo, admin, downstream.ID, root.ID, "node:"+root.ID+":verify"), Kind: "finish_to_finish",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: upstream.ID, RootRecordID: remote.ID, ActivityID: "record:" + remote.ID},
	})
	must(t, err)
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, downstream.ID, root.ID)
	must(t, err)
	var proofID string
	for _, row := range plan.Rows {
		if row.NodeID == "verify" && len(row.GeneratedDeliverables) == 1 {
			proofID = row.GeneratedDeliverables[0].RecordID
		}
	}
	if proofID == "" {
		t.Fatal("automatic node has no generated proof")
	}
	proof, err := readWorkItemRecord(repo, ctx, admin, downstream.ID, proofID)
	must(t, err)
	advance(downstream.ID, advance(downstream.ID, proof, "in_progress"), "done")
	read := func() store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, admin, downstream.ID, root.ID)
		must(t, err)
		return flow
	}
	waiting := read()
	requireNodeState(t, waiting, "verify", "active")
	advance(upstream.ID, remote, "done")
	requireNodeState(t, read(), "verify", "active")
	worked, err := store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("upstream completion did not enqueue a wake")
	}
	completed := read()
	requireNodeState(t, completed, "verify", "completed")
	if completed.Revision != waiting.Revision+1 || completed.Status != "done" {
		t.Fatalf("completed flow revision or status is incorrect: %#v", completed)
	}
}
