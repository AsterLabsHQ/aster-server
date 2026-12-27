package definition_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRequiredNodeWorkTimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	peer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "必填实际工时")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Roles[1].Multiple = true
	definition.Workflows[0].NodeFlow.Nodes[0].RequireActualWorkTime = true
	definition.Workflows[0].NodeFlow.Nodes[0].TimeTrackingDisabled = true
	_, err = saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{SpaceID: space.ID, Name: "校验矛盾的工时设置"}, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_work_time")
	definition.Workflows[0].NodeFlow.Nodes[0].TimeTrackingDisabled = false
	build := &definition.Workflows[0].NodeFlow.Nodes[1]
	build.Completion, build.ReturnToNodeIDs, build.RequireActualWorkTime = "all", []string{"intake"}, true
	definition.Types[0].WorkTimeTracking = configengine.WorkTimeTrackingWorkItem
	saved, err := saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{SpaceID: space.ID, Name: "校验节点工时模式"}, definition)
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), saved.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: saved.DraftRevision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_work_time")
	definition.Types[0].WorkTimeTracking = configengine.WorkTimeTrackingAll
	release := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "工时和节点确认", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, who := range []testworld.Actor{reviewer, peer} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, who.MemberID, "editor")
		must(t, err)
	}
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "工时提交验证",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {reviewer.MemberID, peer.MemberID}, "qa": {admin.MemberID}},
	}, "")
	must(t, err)
	read := func(who testworld.Actor) configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(who), project.ID, item.ID)
		must(t, err)
		return flow
	}
	logTime := func(who testworld.Actor, nodeID, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		entry, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(who), who.RequestID, project.ID, item.ID, planningfixture.CreateWorkTimeEntryInput{
			NodeID: nodeID, WorkDate: "2026-12-01", Minutes: 30,
		}, key)
		must(t, err)
		return entry
	}
	void := func(who testworld.Actor, entry planningfixture.WorkTimeEntry) {
		t.Helper()
		_, err := repo.Planning.VoidWorkTimeEntry(ctx, testSubject(who), who.RequestID, project.ID, item.ID, entry.ID, entry.Revision)
		must(t, err)
	}
	intakeAction := func(flow configmodel.RecordNodeFlow) workitemmodel.RecordNodeActionInput {
		node := requireNodeState(t, flow, "intake", "active")
		return workitemmodel.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt,
			Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")}}
	}
	if preplanned, direct := logTime(reviewer, "build", "before-active"), logTime(admin, "", "work-item-only"); preplanned.NodeAttempt != 0 || direct.NodeAttempt != 0 {
		t.Fatalf("assigned entries should have no attempt before activation or outside a node: %+v / %+v", preplanned, direct)
	}
	initial := read(admin)
	intake := requireNodeState(t, initial, "intake", "active")
	if !intake.CanSubmit || !intake.SubmissionRevision.Valid() || intake.BlockingReason != "" {
		t.Fatalf("node admission exposed the private work-time gate: %+v", intake)
	}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, item.ID, "intake", intakeAction(initial))
	requireDomainError(t, err, http.StatusConflict, "node_work_time_required")
	if after := read(admin); after.Revision != initial.Revision {
		t.Fatalf("failed completion changed the workflow: %+v", after)
	}
	first := logTime(admin, "intake", "active-attempt-one")
	if first.NodeAttempt != 1 {
		t.Fatalf("active registration did not retain the node attempt: %+v", first)
	}
	if node := requireNodeState(t, read(admin), "intake", "active"); !node.CanSubmit || node.SubmissionRevision != intake.SubmissionRevision || node.BlockingReason != "" {
		t.Fatalf("node admission changed solely because work time was registered: %+v", node)
	}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, item.ID, "intake", intakeAction(initial))
	must(t, err)
	beginBuild := read(reviewer)
	buildNode := requireNodeState(t, beginBuild, "build", "active")
	if !buildNode.CanSubmit || !buildNode.SubmissionRevision.Valid() {
		t.Fatalf("assigned member could not submit a vote: %+v", buildNode)
	}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(reviewer), project.ID, item.ID, "build", workitemmodel.RecordNodeActionInput{
		Revision: buildNode.ActionRevision, Attempt: buildNode.Attempt, Action: "confirm",
	})
	must(t, err)
	beforeFinish := requireNodeState(t, read(peer), "build", "active")
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(peer), project.ID, item.ID, "build", workitemmodel.RecordNodeActionInput{
		Revision: beforeFinish.ActionRevision, Attempt: buildNode.Attempt, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "node_work_time_required")
	returned, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(peer), project.ID, item.ID, "build", workitemmodel.RecordNodeActionInput{
		Revision: beforeFinish.ActionRevision, Attempt: buildNode.Attempt, Action: "return", TargetNodeID: "intake", Reason: "重新受理",
	})
	must(t, err)
	second := intakeAction(read(admin))
	if second.Attempt != 2 {
		t.Fatalf("return did not create a new intake attempt: %+v", second)
	}
	oldReceipt := logTime(admin, "intake", "active-attempt-one")
	if oldReceipt.ID != first.ID || oldReceipt.NodeAttempt != first.NodeAttempt {
		t.Fatalf("retry rebound an earlier log to the new attempt: %+v", oldReceipt)
	}
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	batch := workitemmodel.RecordBatchNodeActionInput{ExpectedConfigRevision: projectConfig.Revision,
		Items: []workitemmodel.RecordBatchNodeActionItem{{ID: item.ID, NodeID: "intake", RecordNodeActionInput: second}}}
	blocked, err := repo.Nodes.PreviewNativeBatchNodeActions(ctx, workItemActor(admin), project.ID, batch)
	must(t, err)
	if blocked.CanApply || len(blocked.Items) != 1 || blocked.Items[0].Code != "node_work_time_required" || blocked.PreviewHash != "" {
		t.Fatalf("batch preview accepted evidence from an earlier attempt: %+v", blocked)
	}
	entry := logTime(admin, "intake", "current-attempt-to-void")
	if entry.NodeAttempt != second.Attempt {
		t.Fatalf("reopened node log was bound to the wrong attempt: %+v", entry)
	}
	ready, err := repo.Nodes.PreviewNativeBatchNodeActions(ctx, workItemActor(admin), project.ID, batch)
	must(t, err)
	if !ready.CanApply || ready.PreviewHash == "" {
		t.Fatalf("active attempt evidence did not unblock batch preview: %+v", ready)
	}
	batch.PreviewHash = ready.PreviewHash
	void(admin, entry)
	err = repo.Nodes.ApplyNativeBatchNodeActions(ctx, workItemActor(admin), project.ID, batch)
	requireDomainError(t, err, http.StatusConflict, "node_work_time_required")
	if after := read(admin); after.Revision != returned.Revision {
		t.Fatalf("batch revalidation mutated the node despite voided evidence: %+v", after)
	}
	logTime(admin, "intake", "current-attempt-final")
	err = repo.Nodes.ApplyNativeBatchNodeActions(ctx, workItemActor(admin), project.ID, batch)
	must(t, err)
	requireNodeState(t, read(admin), "intake", "completed")

	current, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	next := current.Configuration
	next.Types[0].WorkTimeTracking = configengine.WorkTimeTrackingDisabled
	for i := range next.Workflows[0].NodeFlow.Nodes {
		next.Workflows[0].NodeFlow.Nodes[i].RequireActualWorkTime = false
	}
	_, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, projectConfig.Revision, next)
	requireDomainError(t, err, http.StatusConflict, "work_time_tracking_required_by_pinned_flow")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
	must(t, err)
	_, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, projectConfig.Revision, next)
	requireDomainError(t, err, http.StatusConflict, "work_time_tracking_required_by_pinned_flow")
}

func TestRequiredNodeWorkTimeMigrationGuardOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "工时必填迁移检查")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types[0].WorkTimeTracking = configengine.WorkTimeTrackingWorkItem
	first := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "仍保有停用类型的项目", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "停用前的工作项"}, "")
	must(t, err)
	draft := definition
	newFlow := projectfixture.NodeFlowDefinition().Workflows[0]
	newFlow.ID, newFlow.Key, newFlow.Name = "required-time-flow", "required-time-flow", "需要登记的目标流程"
	newFlow.NodeFlow.Nodes[0].RequireActualWorkTime = true
	draft.Types[0].Disabled = true
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, newFlow.ID)
	draft.Workflows = append(draft.Workflows, newFlow)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, draft)
	must(t, err)
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: config.Revision, Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
			RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, item.ID), TargetWorkflowID: newFlow.ID,
		}},
	})
	must(t, err)
	if preview.CanApply || len(preview.Items) != 1 || len(preview.Items[0].Issues) != 1 ||
		preview.Items[0].Issues[0].Code != "work_time_tracking_required_by_pinned_flow" {
		t.Fatalf("workflow migration allowed an item that could never register required time: %+v", preview)
	}
}
