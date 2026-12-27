package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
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

func TestRecordNodeTasksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	worker := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点任务空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: "private-note", Key: "private-note", Name: "受限备注", Kind: "text"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "private-note", ReadRoleIDs: []string{"qa"}})
	alternate := config.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "alternate-flow", "alternate-flow", "替代流程"
	config.Workflows = append(config.Workflows, alternate)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, alternate.ID)
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "参与者任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "创建者任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}})
	release := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
		Name: "节点任务归属", SpaceID: space.ID}, release)
	must(t, err)
	for actor, role := range map[testworld.Actor]string{owner: "editor", worker: "editor", viewer: "viewer"} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, role)
		must(t, err)
	}
	parent, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "带节点的交付",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}}}, "")
	must(t, err)
	makeTask := func(actor testworld.Actor, typ, title, node string, assigneeIDs []string) workitemmodel.Record {
		t.Helper()
		out, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typ, Title: title,
			OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: assigneeIDs}, "")
		must(t, err)
		return out
	}
	read := func(actor testworld.Actor, node string) planningbiz.RecordNodeTasks {
		t.Helper()
		out, err := world.Planning.ListRecordNodeTasks(ctx, planningActorForAPITest(t, actor), project.ID, parent.ID, node)
		must(t, err)
		return out
	}
	get := func(actor testworld.Actor, taskID string) planningbiz.RecordTaskNodeBinding {
		t.Helper()
		binding, err := world.Planning.GetRecordTaskNodeBinding(ctx, planningActorForAPITest(t, actor), project.ID, parent.ID, taskID)
		must(t, err)
		if binding.TaskID != taskID || !binding.BindingRevision.Valid() {
			t.Fatalf("invalid binding precondition: %+v", binding)
		}
		return binding
	}
	move := func(actor testworld.Actor, taskID, node string, revision planning.RecordTaskNodeBindingRevision) (planningbiz.RecordTaskNodeBinding, error) {
		t.Helper()
		return world.Planning.SetRecordTaskNode(ctx, planningActorForAPITest(t, actor), project.ID, parent.ID, taskID,
			planningbiz.SetRecordTaskNodeInput{BindingRevision: revision, NodeID: node})
	}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "open-task", Title: "缺失所属工作项", OwnerNodeID: "intake"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_owner_node")
	_, err = createAPITestRecord(t, world.WorkItems, ctx, worker, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "open-task", Title: "不可见源节点", OwnerID: parent.ID, OwnerNodeID: "build"}, "")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	_, err = world.Planning.ListRecordNodeTasks(ctx, planningActorForAPITest(t, viewer), project.ID, parent.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	if got := read(owner, "build"); !got.CanManage || len(got.Items) != 0 {
		t.Fatalf("restricted node owner cannot access tasks: %+v", got)
	}

	task := makeTask(owner, "open-task", "节点里的公开任务", "intake", []string{worker.MemberID})
	ordinary := makeTask(owner, "open-task", "普通子任务", "", nil)
	base := read(viewer, "intake")
	if base.CanManage || base.Truncated || len(base.Items) != 1 || base.Items[0].ID != task.ID ||
		!reflect.DeepEqual(base.Items[0].AssigneeIDs, []string{worker.MemberID}) || base.Items[0].CanMove || !base.Items[0].BindingRevision.Valid() {
		t.Fatalf("visible node tasks projection is incorrect: %+v", base)
	}
	if got := get(viewer, task.ID); got.NodeID != "intake" || got.BindingRevision != base.Items[0].BindingRevision {
		t.Fatalf("list and detail returned different revisions for one binding: %+v", got)
	}
	original := get(owner, task.ID)
	unbound := get(owner, ordinary.ID)
	if unbound.NodeID != "" || original.BindingRevision == unbound.BindingRevision {
		t.Fatalf("distinct tasks shared a binding token: %+v and %+v", original, unbound)
	}
	_, err = move(owner, ordinary.ID, "intake", original.BindingRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_task_node_binding_revision")
	_, err = move(worker, task.ID, "verify", original.BindingRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_task_node_binding_revision")
	hiddenWrite, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, parent.ID, workitemtx.UpdateRecordTxInput{
		Revision: parent.Revision, Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"private mutation"`)},
	})
	must(t, err)
	if hiddenWrite.Revision <= parent.Revision {
		t.Fatal("fixture did not change the parent row revision")
	}
	if got := read(viewer, "intake"); !reflect.DeepEqual(got, base) {
		t.Fatalf("private parent write changed the node task list: %+v", got)
	}
	if got := get(owner, task.ID); got != original {
		t.Fatalf("private parent write changed the task binding precondition: %+v", got)
	}
	private := makeTask(admin, "private-task", "只向任务参与者显示", "intake", nil)
	if got := read(viewer, "intake"); !reflect.DeepEqual(got, base) {
		t.Fatalf("hidden task changed the public projection: before=%+v after=%+v", base, got)
	}
	if got := read(admin, "intake"); len(got.Items) != 2 || !got.CanManage {
		t.Fatalf("project administrator cannot read both attachments: %+v", got)
	}
	state, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, worker), project.ID, parent.ID)
	must(t, err)
	if node := requireNodeState(t, state, "intake", "active"); node.CanSubmit || node.SubmissionRevision.Valid() {
		t.Fatalf("task assignee gained authority to confirm the parent node: %+v", node)
	}
	_, err = move(viewer, task.ID, "verify", base.Items[0].BindingRevision)
	requireStatus(t, err, http.StatusForbidden)
	_, err = move(worker, private.ID, "verify", get(admin, private.ID).BindingRevision)
	requireStatus(t, err, http.StatusNotFound)
	locked := makeTask(owner, "locked-task", "只有创建者可移动", "intake", nil)
	page := read(worker, "intake")
	lockedIndex := slices.IndexFunc(page.Items, func(item planning.RecordNodeTask) bool { return item.ID == locked.ID })
	if len(page.Items) != 2 || lockedIndex < 0 || page.Items[lockedIndex].CanMove {
		t.Fatalf("task update permission is missing from capability hints: %+v", page)
	}
	_, err = move(worker, locked.ID, "verify", get(worker, locked.ID).BindingRevision)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	bound, err := move(owner, task.ID, "build", original.BindingRevision)
	must(t, err)
	if bound.TaskID != task.ID || bound.NodeID != "build" || bound.BindingRevision == original.BindingRevision ||
		get(owner, task.ID) != bound {
		t.Fatalf("move did not produce the current scoped revision and destination: %+v", bound)
	}
	_, err = world.Planning.GetRecordTaskNodeBinding(ctx, planningActorForAPITest(t, worker), project.ID, parent.ID, task.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	_, err = move(worker, task.ID, "", original.BindingRevision)
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	_, err = move(owner, task.ID, "", original.BindingRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_task_node_binding_revision")
	detached, err := move(owner, task.ID, "", bound.BindingRevision)
	must(t, err)
	reattached, err := move(owner, task.ID, "build", detached.BindingRevision)
	must(t, err)
	if reattached.BindingRevision == bound.BindingRevision {
		t.Fatal("re-attaching to the same node reused a previous binding revision")
	}
	_, err = move(owner, task.ID, "", bound.BindingRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_task_node_binding_revision")
	detachedAgain, err := move(owner, task.ID, "", reattached.BindingRevision)
	must(t, err)
	if detachedAgain.BindingRevision == detached.BindingRevision {
		t.Fatal("a subsequent detach reused a previous unbound revision")
	}
	_, err = move(owner, task.ID, "", detached.BindingRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_task_node_binding_revision")
	unchanged, err := move(owner, task.ID, "", detachedAgain.BindingRevision)
	must(t, err)
	if unchanged != detachedAgain || get(owner, task.ID) != detachedAgain {
		t.Fatalf("no-op detach advanced the binding stamp: %+v", unchanged)
	}
	same, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, task.ID)
	must(t, err)
	raw, err := json.Marshal(same)
	must(t, err)
	var recordFields map[string]json.RawMessage
	must(t, json.Unmarshal(raw, &recordFields))
	if same.OwnerID != parent.ID || same.Revision != task.Revision+4 || detachedAgain.NodeID != "" || recordFields["ownerNodeId"] != nil {
		t.Fatalf("detach altered work-item ownership or leaked the node association: %s %+v", raw, detachedAgain)
	}

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, world, admin, project, "节点任务集成", "editor", scopes)
	application := issueEventTestPrincipal(t, world, credential, scopes)
	appPage := read(application, "intake")
	if !appPage.CanManage || len(appPage.Items) != 1 || appPage.Items[0].ID != locked.ID || appPage.Items[0].CanMove {
		t.Fatalf("application list bypassed record or app-specific action scope: %+v", appPage)
	}
	_, err = world.Planning.ListRecordNodeTasks(ctx, planningActorForAPITest(t, application), project.ID, parent.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	appUnbound := get(application, ordinary.ID)
	readOnly := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	writeOnly := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsWrite})
	if got := get(readOnly, ordinary.ID); got != appUnbound {
		t.Fatalf("the same installation did not retain its binding precondition: %+v", got)
	}
	_, err = world.Planning.GetRecordTaskNodeBinding(ctx, planningActorForAPITest(t, writeOnly), project.ID, parent.ID, ordinary.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	for _, restricted := range []testworld.Actor{readOnly, writeOnly} {
		_, err = move(restricted, ordinary.ID, "intake", appUnbound.BindingRevision)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	}
	appBound, err := move(application, ordinary.ID, "intake", appUnbound.BindingRevision)
	must(t, err)
	currentTask, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, ordinary.ID)
	must(t, err)
	if appBound.NodeID != "intake" || appBound.BindingRevision == appUnbound.BindingRevision || currentTask.Revision != ordinary.Revision+1 {
		t.Fatalf("authorized application did not attach an ordinary task: %+v", appBound)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, ordinary.ID, lifecycleFixtureRevision(t, world, owner, project.ID, ordinary.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, ordinary.ID, lifecycleFixtureRevision(t, world, admin, project.ID, ordinary.ID), true)
	must(t, err)
	if got := read(application, "intake"); !reflect.DeepEqual(got, appPage) {
		t.Fatalf("archived node task remained visible: %+v", got)
	}

	projectConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	for _, workflowID := range []string{alternate.ID, config.Workflows[0].ID} {
		currentParent, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, parent.ID)
		must(t, err)
		migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: parent.ID, ExpectedRevision: currentParent.WorkItemRevision, TargetWorkflowID: workflowID}},
		}
		preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration)
		must(t, err)
		_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration, preview.PreviewHash)
		must(t, err)
		if got := read(admin, "intake"); len(got.Items) != 0 {
			t.Fatalf("workflow migration restored a prior binding: %+v", got)
		}
	}
	if got := get(owner, task.ID); got.NodeID != "" || got.BindingRevision == detachedAgain.BindingRevision {
		t.Fatalf("returning to the original pinned workflow restored its precondition: %+v", got)
	}
	_, err = move(owner, task.ID, "", detachedAgain.BindingRevision)
	requireDomainError(t, err, http.StatusConflict, "stale_task_node_binding_revision")
	var internalEvents, publicLeak int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE event_type='work_item.task_node_changed' AND NOT customer_visible AND customer_payload IS NULL
			AND payload->'data' ?& ARRAY['ownerId','previousNodeId','nodeId','workflowId','workflowRevision','workflowEpoch']),
		count(*) FILTER (WHERE customer_payload->'data' ? 'ownerNodeId' OR customer_payload->>'type'='work_item.task_node_changed')
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&internalEvents, &publicLeak))
	if internalEvents != 8 || publicLeak != 0 {
		t.Fatalf("node attachment audit/projection mismatch: internal=%d publicLeak=%d", internalEvents, publicLeak)
	}

	kept := makeTask(owner, "open-task", "归档后仍可查看", "intake", nil)
	before := get(owner, kept.ID)
	children, err := db.QueryContext(ctx, `SELECT task.id::text FROM tasks task JOIN records r ON (r.tenant_id,r.project_id,r.id)=(task.tenant_id,task.project_id,task.id)
		WHERE (task.tenant_id,task.project_id,task.owner_id)=($1,$2,$3) AND r.archived_at IS NULL`, admin.TenantID, project.ID, parent.ID)
	must(t, err)
	var active []string
	for children.Next() {
		var id string
		must(t, children.Scan(&id))
		active = append(active, id)
	}
	must(t, children.Err())
	for _, id := range append(active, parent.ID) {
		_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, id, lifecycleFixtureRevision(t, world, admin, project.ID, id), true)
		must(t, err)
	}
	if got := read(owner, "intake"); got.CanManage || len(got.Items) != 1 || got.Items[0].ID != kept.ID || got.Items[0].CanMove {
		t.Fatalf("node tasks of an archived work item are not read only: %+v", got)
	}
	_, err = move(owner, kept.ID, "", before.BindingRevision)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.Planning.ListRecordNodeTasks(ctx, planningActorForAPITest(t, application), project.ID, parent.ID, "intake")
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
