package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRequiredNodeWorkTimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	peer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "必填实际工时")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Roles[1].Multiple = true
	definition.Workflows[0].NodeFlow.Nodes[0].RequireActualWorkTime = true
	definition.Workflows[0].NodeFlow.Nodes[0].TimeTrackingDisabled = true
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_work_time")
	definition.Workflows[0].NodeFlow.Nodes[0].TimeTrackingDisabled = false
	build := &definition.Workflows[0].NodeFlow.Nodes[1]
	build.Completion, build.ReturnToNodeIDs, build.RequireActualWorkTime = "all", []string{"intake"}, true
	definition.Types[0].WorkTimeTracking = store.WorkTimeTrackingWorkItem
	saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, definition)
	must(t, err)
	_, err = publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_work_time")
	saved.Types[0].WorkTimeTracking = store.WorkTimeTrackingAll
	release := publishDefinitionFixture(t, repo, admin, space.ID, saved)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "工时和节点确认", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, who := range []store.Principal{reviewer, peer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, who.MemberID, "editor")
		must(t, err)
	}
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "工时提交验证",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {reviewer.MemberID, peer.MemberID}, "qa": {admin.MemberID}},
	}, "")
	must(t, err)
	read := func(who store.Principal) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, who, project.ID, item.ID)
		must(t, err)
		return flow
	}
	logTime := func(who store.Principal, nodeID, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		entry, err := store.PlanningForTest(repo).CreateWorkTimeEntry(ctx, who, project.ID, item.ID, planningfixture.CreateWorkTimeEntryInput{
			NodeID: nodeID, WorkDate: "2026-12-01", Minutes: 30,
		}, key)
		must(t, err)
		return entry
	}
	void := func(who store.Principal, entry planningfixture.WorkTimeEntry) {
		t.Helper()
		_, err := store.PlanningForTest(repo).VoidWorkTimeEntry(ctx, who, project.ID, item.ID, entry.ID, entry.Revision)
		must(t, err)
	}
	intakeAction := func(flow store.RecordNodeFlow) store.RecordNodeActionInput {
		node := requireNodeState(t, flow, "intake", "active")
		return store.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: node.Attempt,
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
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake", intakeAction(initial))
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
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake", intakeAction(initial))
	must(t, err)
	beginBuild := read(reviewer)
	buildNode := requireNodeState(t, beginBuild, "build", "active")
	if !buildNode.CanSubmit || !buildNode.SubmissionRevision.Valid() {
		t.Fatalf("assigned member could not submit a vote: %+v", buildNode)
	}
	_, err = repo.ActOnRecordNode(ctx, reviewer, project.ID, item.ID, "build", store.RecordNodeActionInput{
		Revision: buildNode.ActionRevision, Attempt: buildNode.Attempt, Action: "confirm",
	})
	must(t, err)
	beforeFinish := requireNodeState(t, read(peer), "build", "active")
	_, err = repo.ActOnRecordNode(ctx, peer, project.ID, item.ID, "build", store.RecordNodeActionInput{
		Revision: beforeFinish.ActionRevision, Attempt: buildNode.Attempt, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "node_work_time_required")
	returned, err := repo.ActOnRecordNode(ctx, peer, project.ID, item.ID, "build", store.RecordNodeActionInput{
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
	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	batch := store.RecordBatchNodeActionInput{ExpectedConfigRevision: projectConfig.Revision,
		Items: []store.RecordBatchNodeActionItem{{ID: item.ID, NodeID: "intake", RecordNodeActionInput: second}}}
	blocked, err := repo.PreviewNativeRecordBatchNodeActions(ctx, admin, project.ID, batch)
	must(t, err)
	if blocked.CanApply || len(blocked.Items) != 1 || blocked.Items[0].Code != "node_work_time_required" || blocked.PreviewHash != "" {
		t.Fatalf("batch preview accepted evidence from an earlier attempt: %+v", blocked)
	}
	entry := logTime(admin, "intake", "current-attempt-to-void")
	if entry.NodeAttempt != second.Attempt {
		t.Fatalf("reopened node log was bound to the wrong attempt: %+v", entry)
	}
	ready, err := repo.PreviewNativeRecordBatchNodeActions(ctx, admin, project.ID, batch)
	must(t, err)
	if !ready.CanApply || ready.PreviewHash == "" {
		t.Fatalf("active attempt evidence did not unblock batch preview: %+v", ready)
	}
	batch.PreviewHash = ready.PreviewHash
	void(admin, entry)
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, admin, project.ID, batch)
	requireDomainError(t, err, http.StatusConflict, "node_work_time_required")
	if after := read(admin); after.Revision != returned.Revision {
		t.Fatalf("batch revalidation mutated the node despite voided evidence: %+v", after)
	}
	logTime(admin, "intake", "current-attempt-final")
	err = repo.ApplyNativeRecordBatchNodeActions(ctx, admin, project.ID, batch)
	must(t, err)
	requireNodeState(t, read(admin), "intake", "completed")

	next, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	next.Types[0].WorkTimeTracking = store.WorkTimeTrackingDisabled
	for i := range next.Workflows[0].NodeFlow.Nodes {
		next.Workflows[0].NodeFlow.Nodes[i].RequireActualWorkTime = false
	}
	nextRelease := publishDefinitionFixture(t, repo, admin, space.ID, next)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, projectConfig.Revision, nextRelease.Revision)
	requireDomainError(t, err, http.StatusConflict, "work_time_tracking_required_by_pinned_flow")
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID), true)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, projectConfig.Revision, nextRelease.Revision)
	requireDomainError(t, err, http.StatusConflict, "work_time_tracking_required_by_pinned_flow")
}

func TestRequiredNodeWorkTimeMigrationGuardOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工时必填迁移检查")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].WorkTimeTracking = store.WorkTimeTrackingWorkItem
	first := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "仍保有停用类型的项目", SpaceID: space.ID}, first.Revision)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "停用前的工作项"}, "")
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	newFlow := nodeFlowConfiguration().Workflows[0]
	newFlow.ID, newFlow.Key, newFlow.Name = "required-time-flow", "required-time-flow", "需要登记的目标流程"
	newFlow.NodeFlow.Nodes[0].RequireActualWorkTime = true
	draft.Types[0].Disabled = true
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, newFlow.ID)
	draft.Workflows = append(draft.Workflows, newFlow)
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, release.Revision)
	must(t, err)
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: config.Revision, Records: []store.RecordWorkflowMigrationRecordInput{{
			RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, item.ID), TargetWorkflowID: newFlow.ID,
		}},
	})
	must(t, err)
	if preview.CanApply || len(preview.Items) != 1 || len(preview.Items[0].Issues) != 1 ||
		preview.Items[0].Issues[0].Code != "work_time_tracking_required_by_pinned_flow" {
		t.Fatalf("workflow migration allowed an item that could never register required time: %+v", preview)
	}
}
