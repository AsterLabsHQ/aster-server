package planning_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanActivityRuntimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "plan-activity-runtime"}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin", RequestID: owner.RequestID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "计划活动依赖运行")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].IsTask, config.Types[1].IsTask = true, true
	config.Workflows[0].NodeFlow.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	config.Workflows[0].NodeFlow.Nodes[1].FormID = "evidence-form"
	first := publishPlanTemplate(t, repo, owner, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "计划活动依赖运行项目", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(kind, title, ownerID string, qaMembers ...string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: ownerID}
		if kind == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {owner.MemberID}, "qa": qaMembers}
		}
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, input, "")
		must(t, err)
		return record
	}
	root := create("delivery", "交付流程", "", owner.MemberID, editor.MemberID)
	startTask := create("issue", "等受理后开始", root.ID)
	finishTask := create("issue", "等受理后结束", root.ID)
	nodeTask := create("delivery", "等会签后结束的节点任务", root.ID, owner.MemberID)
	add := func(target workitemmodel.Record, targetNode string, predecessor workitemmodel.Record, predecessorNode, kind string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
			(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, owner.TenantID, project.ID, root.ID, target.ID, targetNode, predecessor.ID, predecessorNode, kind)
		must(t, err)
	}
	add(startTask, "", root, "intake", "finish_to_start")
	add(finishTask, "", root, "intake", "finish_to_finish")
	add(root, "review", finishTask, "", "finish_to_finish")
	add(nodeTask, "", root, "review", "finish_to_finish")
	add(root, "", root, "review", "finish_to_finish")
	move := func(record workitemmodel.Record, status string) (workitemmodel.Record, error) {
		return repo.WorkItems.UpdateRecord(ctx, workItemActor(owner), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
	}
	act := func(actor testworld.Actor, record workitemmodel.Record, node string, attempt int, withEvidence bool) (configmodel.RecordNodeFlow, error) {
		input := workitemmodel.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, project.ID, record.ID, node), Attempt: attempt, Action: "confirm"}
		if withEvidence {
			input.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"交付凭证"`)}
		}
		return repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, record.ID, node, input)
	}
	_, err = move(startTask, "reviewing")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	finishTask, err = move(finishTask, "reviewing")
	must(t, err)
	_, err = move(finishTask, "closed")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(owner), project.ID, finishTask.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, finishTask.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_plan_activity_dependencies")

	flow, err := act(owner, root, "intake", 1, false)
	must(t, err)
	flow, err = act(owner, root, "review", 1, false)
	must(t, err)
	if votes := workflowBatchAttempt(t, flow, "review", 1).Votes; len(votes) != 1 || votes[0].MemberID != owner.MemberID {
		t.Fatalf("the dependency blocked an early vote: %+v", flow)
	}
	assertBlockedFinalVote := func(actor testworld.Actor, record workitemmodel.Record, node string, currentFlow configmodel.RecordNodeFlow) {
		t.Helper()
		attempt := 1
		for _, state := range currentFlow.Nodes {
			if state.NodeID == node {
				attempt = state.Attempt
			}
		}
		outboxCount := func() int {
			t.Helper()
			var count int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2`, owner.TenantID, project.ID).Scan(&count))
			return count
		}
		beforeEvents := outboxCount()
		_, err := act(actor, record, node, attempt, true)
		requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
		after, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, record.ID)
		must(t, err)
		actualRecord, err := repo.WorkItems.Record(ctx, workItemActor(owner), project.ID, record.ID)
		must(t, err)
		if !reflect.DeepEqual(after, currentFlow) || len(actualRecord.Values["evidence"]) != 0 || outboxCount() != beforeEvents {
			t.Fatalf("blocked final vote changed the ledger, form values, revision or events: before=%+v after=%+v", currentFlow, after)
		}
	}
	assertBlockedFinalVote(editor, root, "review", flow)
	flow, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(editor), project.ID, root.ID, "review", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, editor, project.ID, root.ID, "review"), Attempt: 1, Action: "return", TargetNodeID: "intake", Reason: "重新受理",
	})
	must(t, err)
	_, err = move(startTask, "reviewing")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	_, err = move(finishTask, "closed")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")

	beforeConfig, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	config = *first.Definition
	config.Workflows[0].Name = "新版交付流程"
	config.Workflows[1].Name = "新版缺陷流程"
	reviseWorkflow(&config.Workflows[0])
	reviseWorkflow(&config.Workflows[1])
	second := publishPlanTemplate(t, repo, owner, space.ID, config)
	adopted, err := adoptPlanDefinition(ctx, repo, owner, project.ID, beforeConfig.Revision, *second.Definition)
	must(t, err)
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(owner), project.ID, workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{
			{RecordID: root.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, root.ID)},
			{RecordID: finishTask.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, finishTask.ID), TargetStatusID: "closed"},
		},
	})
	must(t, err)
	for i, expected := range []string{"workflow_migration_has_plan_activity_dependencies", "plan_activity_predecessors_incomplete_for_finish"} {
		if preview.CanApply || !slices.ContainsFunc(preview.Items[i].Issues, func(issue configmodel.ConfigurationIssue) bool { return issue.Code == expected }) {
			t.Fatalf("migration didn't enforce related activity dependency %q: %+v", expected, preview)
		}
	}

	flow, err = act(owner, root, "intake", 2, false)
	must(t, err)
	_, err = move(startTask, "reviewing")
	must(t, err)
	_, err = move(finishTask, "closed")
	must(t, err)
	taskFlow, err := act(owner, nodeTask, "intake", 1, false)
	must(t, err)
	assertBlockedFinalVote(owner, nodeTask, "review", taskFlow)
	flow, err = act(owner, root, "review", 2, false)
	must(t, err)
	flow, err = act(editor, root, "review", 2, true)
	must(t, err)
	finished, err := act(owner, nodeTask, "review", 1, true)
	must(t, err)
	if flow.Status != "released" || finished.Status != "released" {
		t.Fatalf("completing predecessor did not release dependents: root=%+v task=%+v", flow, finished)
	}
}
