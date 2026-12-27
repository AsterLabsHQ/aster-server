package planning_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectPlanDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "cross-project-plan"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "跨项目计划空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "wbs-task", Key: "wbs-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "wbs-private", Key: "wbs-private", Name: "内部任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "wbs-flow-task", Key: "wbs-flow-task", Name: "带节点任务", IsTask: true,
			RoleIDs: []string{"lead"}, WorkflowIDs: []string{"wbs-flow"}, DefaultWorkflowID: "wbs-flow"},
	)
	config.Workflows = append(config.Workflows, configmodel.ProjectWorkflow{ID: "wbs-flow", Key: "wbs-flow", Name: "任务节点流程",
		InitialStatusID: "draft", Statuses: config.Workflows[0].Statuses, NodeFlow: &configmodel.ProjectNodeFlow{
			StartNodeID: "check", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "check", Name: "检查", Completion: "any", RoleIDs: []string{"lead"}}},
		}})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return project
	}
	targetProject, predecessorProject := createProject("下游交付"), createProject("上游实施")
	create := func(project definitionmodel.Project, kind, owner, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, OwnerID: owner, Title: title}
		if kind == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}}
		}
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, "")
		must(t, err)
		return record
	}
	targetRoot := create(targetProject, "delivery", "", "下游计划")
	predecessorRoot := create(predecessorProject, "delivery", "", "上游计划")
	wrongRoot := create(predecessorProject, "delivery", "", "无关计划")
	targetTask := create(targetProject, "wbs-task", targetRoot.ID, "下游任务")
	finishTask := create(targetProject, "wbs-task", targetRoot.ID, "下游联调")
	upstream := create(predecessorProject, "wbs-task", predecessorRoot.ID, "上游任务")
	hidden := create(predecessorProject, "wbs-private", predecessorRoot.ID, "上游内部任务")
	nested, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), predecessorProject.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "wbs-flow-task", OwnerID: hidden.ID, Title: "受限分支的子任务", RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
	}, "")
	must(t, err)
	nestedNode := planning.CrossProjectPlanEndpoint{ProjectID: predecessorProject.ID, RootRecordID: nested.ID,
		ActivityID: "node:" + nested.ID + ":check"}
	taskID := func(record workitemmodel.Record) string { return "record:" + record.ID }
	intakeID := func(record workitemmodel.Record) string { return "node:" + record.ID + ":intake" }
	peer := func(activityID string) planning.CrossProjectPlanEndpoint {
		return planning.CrossProjectPlanEndpoint{ProjectID: predecessorProject.ID, RootRecordID: predecessorRoot.ID, ActivityID: activityID}
	}
	patch := func(actor testworld.Actor, input planningbiz.UpdateCrossProjectPlanDependencyInput) (planningbiz.RecordPlanActivityDependencyResult, error) {
		t.Helper()
		return repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(actor), targetProject.ID, targetRoot.ID, input)
	}
	list := func(actor testworld.Actor, project definitionmodel.Project, root workitemmodel.Record, query planningbiz.CrossProjectPlanDependencyQuery) planningbiz.CrossProjectPlanDependencyPage {
		t.Helper()
		page, err := repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(actor), project.ID, root.ID, query)
		must(t, err)
		return page
	}
	const fs, ff = "finish_to_start", "finish_to_finish"
	input := planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: taskID(targetTask), Revision: "1111111111111111111111111111111111111111111111111111111111111111", Predecessor: peer(taskID(upstream)), Kind: fs,
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), targetProject.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = patch(editor, input)
	requireStatus(t, err, http.StatusNotFound)
	foreign := testworld.Actor{TenantID: "other-plan-tenant", MemberID: admin.MemberID}
	_, err = patch(foreign, input)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), predecessorProject.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = patch(editor, input)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), predecessorProject.ID, editor.MemberID, "editor")
	must(t, err)

	input.Revision = planActivityRevisionFixture(t, repo, editor, targetProject.ID, targetRoot.ID, taskID(targetTask))
	invalid := input
	invalid.Predecessor.RootRecordID = wrongRoot.ID
	_, err = patch(editor, invalid)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_dependency_not_found")
	invalid.Predecessor = peer(taskID(hidden))
	_, err = patch(editor, invalid)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_dependency_not_found")
	_, err = repo.WorkItems.Record(ctx, workItemActor(editor), predecessorProject.ID, nested.ID)
	must(t, err)
	invalid.Predecessor = nestedNode
	_, err = patch(editor, invalid)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_dependency_not_found")
	alternateRoot := input
	alternateRoot.Predecessor.RootRecordID = upstream.ID
	_, err = patch(editor, alternateRoot)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_dependency_not_found")
	_, err = patch(editor, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	adminInput := input
	adminInput.Revision = planActivityRevisionFixture(t, repo, admin, targetProject.ID, targetRoot.ID, input.TargetID)
	added, err := patch(admin, adminInput)
	must(t, err)
	for _, project := range []definitionmodel.Project{targetProject, predecessorProject} {
		_, err = repo.Definition.DeleteProject(ctx, definitionActorForTest(admin), project.ID, 1)
		requireDomainError(t, err, http.StatusConflict, "project_has_cross_project_plan_dependencies")
	}
	if added.RecordID != targetTask.ID || added.Revision != targetTask.Revision+1 {
		t.Fatalf("unexpected revision after creating the edge: %+v", added)
	}
	_, err = patch(editor, input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	input.Revision = planActivityRevisionFixture(t, repo, editor, targetProject.ID, targetRoot.ID, input.TargetID)
	alternateRoot.Revision = input.Revision
	_, err = patch(editor, alternateRoot)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_dependency_not_found")
	unchanged, err := patch(editor, input)
	must(t, err)
	if unchanged.RecordID != added.RecordID || unchanged.Revision != added.Revision || unchanged.ActivityRevision != input.Revision {
		t.Fatalf("equivalent update wrote a revision: %+v", unchanged)
	}
	targetTask.Revision = added.Revision
	initial := list(editor, targetProject, targetRoot, planningbiz.CrossProjectPlanDependencyQuery{})
	if len(initial.Items) != 1 || initial.Items[0].Predecessor != input.Predecessor || initial.Items[0].Kind != fs ||
		initial.Items[0].Target.ActivityID != taskID(targetTask) || initial.Items[0].ID == "" {
		t.Fatalf("unexpected visible dependency: %+v", initial)
	}
	inverse := list(editor, predecessorProject, predecessorRoot, planningbiz.CrossProjectPlanDependencyQuery{})
	if len(inverse.Items) != 1 || inverse.Items[0] != initial.Items[0] {
		t.Fatalf("the two plans do not see the same edge: %+v", inverse)
	}

	started, done := "in_progress", "done"
	move := func(actor testworld.Actor, project definitionmodel.Project, task workitemmodel.Record, status *string) (workitemmodel.Record, error) {
		return repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: status})
	}
	_, err = move(editor, targetProject, targetTask, &started)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), predecessorProject.ID, upstream.ID, lifecycleFixtureRevision(t, repo, admin, predecessorProject.ID, upstream.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_plan_activity_dependencies")

	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), predecessorProject.ID, editor.MemberID))
	afterRevoke := list(editor, targetProject, targetRoot, planningbiz.CrossProjectPlanDependencyQuery{Limit: 1})
	if len(afterRevoke.Items) != 0 || afterRevoke.NextCursor != "" {
		t.Fatalf("dependency leaked after revoking peer access: %+v", afterRevoke)
	}
	_, err = move(editor, targetProject, targetTask, &started)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), predecessorProject.ID, editor.MemberID, "editor")
	must(t, err)

	credential := installLinkTestApplication(t, repo, admin, targetProject, "跨项目计划应用", "editor",
		[]string{"work_items:read", "work_items:write"})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	nodeGate := planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: intakeID(targetRoot), Revision: planActivityRevisionFixture(t, repo, app, targetProject.ID, targetRoot.ID, intakeID(targetRoot)), Predecessor: peer(taskID(upstream)), Kind: ff,
	}
	_, err = patch(app, nodeGate)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, predecessorProject.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = patch(app, nodeGate)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	adminNodeGate := nodeGate
	adminNodeGate.Revision = planActivityRevisionFixture(t, repo, admin, targetProject.ID, targetRoot.ID, nodeGate.TargetID)
	nodeAdded, err := patch(admin, adminNodeGate)
	must(t, err)
	targetRoot.Revision = nodeAdded.Revision
	nodeGate.Revision = planActivityRevisionFixture(t, repo, app, targetProject.ID, targetRoot.ID, nodeGate.TargetID)
	repeatedNodeGate, err := patch(app, nodeGate)
	must(t, err)
	if repeatedNodeGate.ActivityRevision != nodeGate.Revision || repeatedNodeGate.Revision != nodeAdded.Revision {
		t.Fatalf("scoped installation retry advanced the edge: %+v", repeatedNodeGate)
	}
	taskGate := planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: taskID(finishTask), Revision: planActivityRevisionFixture(t, repo, editor, targetProject.ID, targetRoot.ID, taskID(finishTask)), Predecessor: peer(intakeID(predecessorRoot)), Kind: ff,
	}
	adminTaskGate := taskGate
	adminTaskGate.Revision = planActivityRevisionFixture(t, repo, admin, targetProject.ID, targetRoot.ID, taskGate.TargetID)
	taskAdded, err := patch(admin, adminTaskGate)
	must(t, err)
	finishTask.Revision = taskAdded.Revision
	privateGate := taskGate
	privateGate.Revision, privateGate.Predecessor = planActivityRevisionFixture(t, repo, admin, targetProject.ID, targetRoot.ID, taskID(finishTask)), nestedNode
	privateAdded, err := patch(admin, privateGate)
	must(t, err)
	finishTask.Revision = privateAdded.Revision
	privateGate.Revision, privateGate.Kind, privateGate.Remove = privateAdded.ActivityRevision, "", true

	first := list(editor, targetProject, targetRoot, planningbiz.CrossProjectPlanDependencyQuery{Limit: 2})
	more := list(editor, targetProject, targetRoot, planningbiz.CrossProjectPlanDependencyQuery{Limit: 2, Cursor: first.NextCursor})
	if len(first.Items) != 2 || first.NextCursor == "" || len(more.Items) != 1 || more.NextCursor != "" {
		t.Fatalf("pagination did not filter the private endpoint: first=%+v more=%+v", first, more)
	}
	for _, edge := range append(first.Items, more.Items...) {
		if edge.Predecessor == nestedNode {
			t.Fatalf("private endpoint was exposed: %+v", edge)
		}
	}
	_, err = repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(editor), predecessorProject.ID, predecessorRoot.ID,
		planningbiz.CrossProjectPlanDependencyQuery{Cursor: first.NextCursor})
	requireStatus(t, err, http.StatusBadRequest)
	if page := list(app, targetProject, targetRoot, planningbiz.CrossProjectPlanDependencyQuery{}); len(page.Items) != 3 {
		t.Fatalf("bilaterally authorized application saw unexpected edges: %+v", page)
	}
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, predecessorProject.ID))
	if page := list(app, targetProject, targetRoot, planningbiz.CrossProjectPlanDependencyQuery{}); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("application retained access after removing grant: %+v", page)
	}

	confirm := func(project definitionmodel.Project, root workitemmodel.Record) error {
		_, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, root.ID, "intake", workitemmodel.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, root.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
		})
		return err
	}
	requireDomainError(t, confirm(targetProject, targetRoot), http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	upstream, err = move(admin, predecessorProject, upstream, &started)
	must(t, err)
	upstream, err = move(admin, predecessorProject, upstream, &done)
	must(t, err)
	// A parked predecessor remains a dependency. Its completion becomes usable again after restoration.
	_, err = db.ExecContext(ctx, `UPDATE projects SET deleted_at=statement_timestamp(), deleted_by_member_id=$3, lifecycle_revision=2
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, predecessorProject.ID, admin.MemberID)
	must(t, err)
	_, err = move(editor, targetProject, targetTask, &started)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	requireDomainError(t, confirm(targetProject, targetRoot), http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	_, err = db.ExecContext(ctx, `UPDATE projects SET deleted_at=NULL, deleted_by_member_id=NULL, lifecycle_revision=3
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, predecessorProject.ID)
	must(t, err)
	_, err = move(editor, targetProject, targetTask, &started)
	must(t, err)
	must(t, confirm(targetProject, targetRoot))
	removed, err := patch(admin, privateGate)
	must(t, err)
	finishTask.Revision = removed.Revision
	finishTask, err = move(editor, targetProject, finishTask, &started)
	must(t, err)
	stricter := taskGate
	stricter.Kind, stricter.Revision = fs, planActivityRevisionFixture(t, repo, editor, targetProject.ID, targetRoot.ID, taskID(finishTask))
	_, err = patch(editor, stricter)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_predecessor_incomplete")
	_, err = move(editor, targetProject, finishTask, &done)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	must(t, confirm(predecessorProject, predecessorRoot))
	finishTask, err = move(editor, targetProject, finishTask, &done)
	must(t, err)

	taskGate.Kind, taskGate.Remove, taskGate.Revision = "", true, planActivityRevisionFixture(t, repo, editor, targetProject.ID, targetRoot.ID, taskID(finishTask))
	removed, err = patch(editor, taskGate)
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), targetProject.ID, finishTask.ID, lifecycleFixtureRevision(t, repo, admin, targetProject.ID, finishTask.ID), true)
	must(t, err)
	var audited, outbox int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND project_id=$2
			AND event_type='work_item.cross_project_plan_dependency_updated'
			AND details = jsonb_build_object('operation', details->>'operation', 'kind', details->>'kind')),
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
			AND event_type='work_item.cross_project_plan_dependency_updated' AND NOT customer_visible)`,
		admin.TenantID, targetProject.ID).Scan(&audited, &outbox))
	if audited != 6 || outbox != audited {
		t.Fatalf("expected one internal audit and outbox event per change, got audit=%d outbox=%d", audited, outbox)
	}
	for _, reader := range []testworld.Actor{editor, admin} {
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(reader), targetProject.ID, finishTask.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
			return entry.Type == "work_item.cross_project_plan_dependency_updated"
		})
		if index < 0 || string(history.Items[index].Data) != `{"kind":"finish_to_finish","operation":"remove"}` {
			t.Fatalf("cross-project dependency history mismatch for %s: %+v", reader.MemberID, history.Items)
		}
	}
}
