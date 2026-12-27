package planning_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectFinishWakesDeliverableAutomaticNodeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "跨项目交付验收")
	must(t, err)
	statuses := []configmodel.WorkflowStatus{
		{ID: "todo", Name: "待办", Category: "todo"}, {ID: "active", Name: "进行中", Category: "in_progress"},
		{ID: "done", Name: "完成", Category: "done"},
	}
	release := publishPlanTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "review", Key: "review", Name: "验收", DefaultWorkflowID: "review-flow", WorkflowIDs: []string{"review-flow"}},
			{ID: "proof", Key: "proof", Name: "交付物"}, {ID: "task", Key: "task", Name: "任务", IsTask: true},
		}, Workflows: []configmodel.ProjectWorkflow{{ID: "review-flow", Key: "review-flow", Name: "验收流程", InitialStatusID: "todo", Statuses: statuses,
			NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "verify", InProgressStatusID: "active", CompletedStatusID: "done",
				Nodes: []configmodel.ProjectWorkflowNode{{ID: "verify", Name: "验证", Completion: "automatic", AutoCompleteOnDeliverables: true,
					PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
						{ID: "acceptance-proof", TargetTypeID: "proof", Title: "验收材料", RequireCompletion: true},
					}}}}},
		}},
	})
	project := func(name string) definitionmodel.Project {
		t.Helper()
		result, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return result
	}
	upstream, downstream := project("外部部署"), project("下游验收")
	create := func(projectID, typeID string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: typeID}, "")
		must(t, err)
		return record
	}
	advance := func(projectID string, record workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		result, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), projectID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return result
	}
	remote := advance(upstream.ID, create(upstream.ID, "task"), "in_progress")
	root := create(downstream.ID, "review")
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), downstream.ID, root.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + root.ID + ":verify", Revision: planActivityRevisionFixture(t, repo, admin, downstream.ID, root.ID, "node:"+root.ID+":verify"), Kind: "finish_to_finish",
		Predecessor: planning.CrossProjectPlanEndpoint{ProjectID: upstream.ID, RootRecordID: remote.ID, ActivityID: "record:" + remote.ID},
	})
	must(t, err)
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), downstream.ID, root.ID)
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
	proof, err := repo.WorkItems.Record(ctx, workItemActor(admin), downstream.ID, proofID)
	must(t, err)
	advance(downstream.ID, advance(downstream.ID, proof, "in_progress"), "done")
	read := func() configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), downstream.ID, root.ID)
		must(t, err)
		return flow
	}
	waiting := read()
	requireNodeState(t, waiting, "verify", "active")
	advance(upstream.ID, remote, "done")
	requireNodeState(t, read(), "verify", "active")
	worked, err := repo.Planning.RunNextCrossProjectNodeStart(ctx)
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
