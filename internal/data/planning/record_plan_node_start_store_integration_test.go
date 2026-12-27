package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPlanNodeStartCrossRecordOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "节点开始依赖验证")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
	config.Types[1].IsTask = true
	config.Types[1].WorkflowIDs = append(config.Types[1].WorkflowIDs, "alternate-issue")
	alternate := config.Workflows[1]
	alternate.ID, alternate.Key, alternate.Name = "alternate-issue", "alternate-issue", "替换流程"
	config.Workflows = append(config.Workflows, alternate)
	release := publishPlanTemplate(t, repo, owner, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "节点开始依赖项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)

	const fs = "finish_to_start"
	create := func(kind, ownerID, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, OwnerID: ownerID, Title: title}
		if kind == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID}}
		}
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, input, "")
		must(t, err)
		return record
	}
	set := func(actor testworld.Actor, root workitemmodel.Record, node string, predecessor workitemmodel.Record) (planningbiz.RecordPlanActivityDependencyResult, error) {
		return repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(actor), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
			Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "node:"+root.ID+":"+node), TargetID: "node:" + root.ID + ":" + node,
			Set: []planningbiz.PlanActivityDependency{{PredecessorID: "record:" + predecessor.ID, Kind: fs}},
		})
	}
	flow := func(recordID string) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, recordID)
		must(t, err)
		return result
	}
	review := func(result configmodel.RecordNodeFlow) configmodel.RecordNode {
		t.Helper()
		index := slices.IndexFunc(result.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == "review" })
		if index < 0 {
			t.Fatalf("review node missing: %+v", result)
		}
		return result.Nodes[index]
	}
	assertReview := func(result configmodel.RecordNodeFlow, state string, attempt int, revision int64) {
		t.Helper()
		if node := review(result); node.State != state || node.Attempt != attempt || result.Revision != revision || result.Status != "building" {
			t.Fatalf("review at record revision %d should be %s attempt %d: %+v", revision, state, attempt, result)
		}
	}
	confirmStart := func(root workitemmodel.Record, revision int64) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(owner), project.ID, root.ID, "intake", workitemmodel.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo.Nodes, owner, project.ID, root.ID, "intake"), Attempt: 1, Action: "confirm"})
		must(t, err)
		assertReview(result, "waiting", 0, revision+1)
		return result
	}
	move := func(task workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		result, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: &status})
		must(t, err)
		return result
	}
	assertActivationEvent := func(recordID string, revision int64) {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
			WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND event_type='work_item.node_activated'
			AND resource_revision=$4 AND details->>'nodeId'='review'`, owner.TenantID, project.ID, recordID, revision).Scan(&count))
		if count != 1 {
			t.Fatalf("expected one review activation at record revision %d, found %d", revision, count)
		}
	}

	root := create("delivery", "", "直接流转唤醒")
	task := create("issue", root.ID, "前置任务一")
	other := create("issue", root.ID, "前置任务二")
	_, err = set(owner, root, "intake", task)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_predecessor_incomplete")
	_, err = set(editor, root, "review", task)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	linked, err := set(owner, root, "review", task)
	must(t, err)
	root.Revision = linked.Revision
	linked, err = set(owner, root, "review", other)
	must(t, err)
	held := confirmStart(root, linked.Revision)
	move(move(task, "reviewing"), "closed")
	assertReview(flow(root.ID), "waiting", 0, held.Revision)
	move(move(other, "reviewing"), "closed")
	assertReview(flow(root.ID), "active", 1, held.Revision+1)
	assertActivationEvent(root.ID, held.Revision+1)

	removeRoot := create("delivery", "", "解除依赖唤醒")
	removeTask := create("issue", removeRoot.ID, "待解除的任务")
	linked, err = set(owner, removeRoot, "review", removeTask)
	must(t, err)
	held = confirmStart(removeRoot, linked.Revision)
	removed, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(owner), project.ID, removeRoot.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, owner, project.ID, removeRoot.ID, "node:"+removeRoot.ID+":review"), TargetID: "node:" + removeRoot.ID + ":review", Remove: []string{"record:" + removeTask.ID},
	})
	must(t, err)
	if removed.Revision != held.Revision+1 {
		t.Fatalf("dependency removal should share its single revision with activation: %+v", removed)
	}
	assertReview(flow(removeRoot.ID), "active", 1, removed.Revision)
	assertActivationEvent(removeRoot.ID, removed.Revision)

	migrationRoot := create("delivery", "", "流程迁移唤醒")
	migrationTask := create("issue", migrationRoot.ID, "待迁移的前置任务")
	linked, err = set(owner, migrationRoot, "review", migrationTask)
	must(t, err)
	held = confirmStart(migrationRoot, linked.Revision)
	input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision, Records: []workitemmodel.RecordWorkflowMigrationRecordInput{
		{RecordID: migrationRoot.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, migrationRoot.ID)},
		{RecordID: migrationTask.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, migrationTask.ID), TargetWorkflowID: "alternate-issue", TargetStatusID: "closed"},
	}}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(owner), project.ID, input)
	must(t, err)
	if !preview.CanApply || len(preview.Items) != 2 || preview.Items[0].Action != "unchanged" || preview.Items[1].Action != "migrate" {
		t.Fatalf("expected a linked no-change node owner and a task migration: %+v", preview)
	}
	assertReview(flow(migrationRoot.ID), "waiting", 0, held.Revision)
	result, err := repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(owner), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 2 || result.Items[0].ID != migrationRoot.ID || result.Items[0].Revision != held.Revision+1 || result.Items[1].Status != "closed" {
		t.Fatalf("batch returned stale owner revision or did not complete its predecessor: %+v", result)
	}
	assertReview(flow(migrationRoot.ID), "active", 1, held.Revision+1)
	assertActivationEvent(migrationRoot.ID, held.Revision+1)
}
