package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordNodeTasksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	worker := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := repo.CreateSpace(ctx, admin, "节点任务空间")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	alternate := config.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "alternate-flow", "alternate-flow", "替代流程"
	config.Workflows = append(config.Workflows, alternate)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, alternate.ID)
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "参与者任务", IsTask: true, Visibility: "participants"},
		store.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "创建者任务", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "节点任务归属", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for actor, role := range map[store.Principal]string{owner: "editor", worker: "editor", viewer: "viewer"} {
		_, err := repo.SetProjectMember(ctx, admin, project.ID, actor.MemberID, role)
		must(t, err)
	}
	parent, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "带节点的交付",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}}}, "")
	must(t, err)
	makeTask := func(actor store.Principal, typ, title, node string, assigneeIDs []string) store.Record {
		t.Helper()
		out, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: typ, Title: title,
			OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: assigneeIDs}, "")
		must(t, err)
		return out
	}
	read := func(actor store.Principal, node string) store.RecordNodeTasks {
		t.Helper()
		out, err := repo.ListRecordNodeTasks(ctx, actor, project.ID, parent.ID, node)
		must(t, err)
		return out
	}
	move := func(actor store.Principal, task store.Record, node string) (store.RecordTaskNodeBinding, error) {
		t.Helper()
		return repo.SetRecordTaskNode(ctx, actor, project.ID, parent.ID, task.ID,
			store.SetRecordTaskNodeInput{RecordRevision: parent.Revision, TaskRevision: task.Revision, NodeID: node})
	}
	_, err = repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "open-task", Title: "缺失所属工作项", OwnerNodeID: "intake"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_owner_node")
	_, err = repo.CreateRecord(ctx, worker, project.ID, store.CreateRecordInput{TypeID: "open-task", Title: "不可见源节点", OwnerID: parent.ID, OwnerNodeID: "build"}, "")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	_, err = repo.ListRecordNodeTasks(ctx, viewer, project.ID, parent.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	if got := read(owner, "build"); !got.CanManage || len(got.Items) != 0 {
		t.Fatalf("restricted node owner cannot access tasks: %+v", got)
	}

	task := makeTask(owner, "open-task", "节点里的公开任务", "intake", []string{worker.MemberID})
	ordinary := makeTask(owner, "open-task", "普通子任务", "", nil)
	base := read(viewer, "intake")
	if base.RecordRevision != parent.Revision || base.CanManage || base.Truncated || len(base.Items) != 1 || base.Items[0].ID != task.ID ||
		!reflect.DeepEqual(base.Items[0].AssigneeIDs, []string{worker.MemberID}) || base.Items[0].CanMove {
		t.Fatalf("visible node tasks projection is incorrect: %+v", base)
	}
	private := makeTask(admin, "private-task", "只向任务参与者显示", "intake", nil)
	if got := read(viewer, "intake"); !reflect.DeepEqual(got, base) {
		t.Fatalf("hidden task changed the public projection: before=%+v after=%+v", base, got)
	}
	if got := read(admin, "intake"); len(got.Items) != 2 || !got.CanManage {
		t.Fatalf("project administrator cannot read both attachments: %+v", got)
	}
	state, err := repo.RecordNodeFlow(ctx, worker, project.ID, parent.ID)
	must(t, err)
	if node := requireNodeState(t, state, "intake", "active"); node.CanConfirm {
		t.Fatalf("task assignee gained authority to confirm the parent node: %+v", node)
	}
	_, err = move(viewer, task, "verify")
	requireStatus(t, err, http.StatusForbidden)
	_, err = move(worker, private, "verify")
	requireStatus(t, err, http.StatusNotFound)
	locked := makeTask(owner, "locked-task", "只有创建者可移动", "intake", nil)
	page := read(worker, "intake")
	lockedIndex := slices.IndexFunc(page.Items, func(item store.RecordNodeTask) bool { return item.ID == locked.ID })
	if len(page.Items) != 2 || lockedIndex < 0 || page.Items[lockedIndex].CanMove {
		t.Fatalf("task update permission is missing from capability hints: %+v", page)
	}
	_, err = move(worker, locked, "verify")
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	bound, err := move(owner, task, "build")
	must(t, err)
	if bound.TaskID != task.ID || bound.NodeID != "build" || bound.Revision != task.Revision+1 {
		t.Fatalf("move did not update the task revision and destination: %+v", bound)
	}
	_, err = move(worker, store.Record{ID: task.ID, Revision: bound.Revision}, "")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	_, err = move(owner, task, "")
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	task.Revision = bound.Revision
	detached, err := move(owner, task, "")
	must(t, err)
	same, err := repo.Record(ctx, owner, project.ID, task.ID)
	must(t, err)
	raw, err := json.Marshal(same)
	must(t, err)
	var recordFields map[string]json.RawMessage
	must(t, json.Unmarshal(raw, &recordFields))
	if same.OwnerID != parent.ID || same.Revision != detached.Revision || detached.NodeID != "" || recordFields["ownerNodeId"] != nil {
		t.Fatalf("detach altered work-item ownership or leaked the node association: %s %+v", raw, detached)
	}

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "节点任务集成", "editor", scopes)
	application := issueEventTestPrincipal(t, repo, credential, scopes)
	appPage := read(application, "intake")
	if !appPage.CanManage || len(appPage.Items) != 1 || appPage.Items[0].ID != locked.ID || appPage.Items[0].CanMove {
		t.Fatalf("application list bypassed record or app-specific action scope: %+v", appPage)
	}
	_, err = repo.ListRecordNodeTasks(ctx, application, project.ID, parent.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	appBound, err := move(application, ordinary, "intake")
	must(t, err)
	if appBound.NodeID != "intake" || appBound.Revision != ordinary.Revision+1 {
		t.Fatalf("authorized application did not attach an ordinary task: %+v", appBound)
	}
	_, err = repo.SetRecordArchived(ctx, owner, project.ID, ordinary.ID, appBound.Revision, true)
	must(t, err)
	if got := read(application, "intake"); !reflect.DeepEqual(got, appPage) {
		t.Fatalf("archived node task remained visible: %+v", got)
	}

	projectConfig, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	for _, workflowID := range []string{alternate.ID, config.Workflows[0].ID} {
		migration := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision,
			Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: parent.ID, ExpectedRevision: read(admin, "intake").RecordRevision, TargetWorkflowID: workflowID}},
		}
		preview, err := repo.PreviewRecordWorkflowMigration(ctx, admin, project.ID, migration)
		must(t, err)
		_, err = repo.ApplyRecordWorkflowMigration(ctx, admin, project.ID, migration, preview.PreviewHash)
		must(t, err)
		if got := read(admin, "intake"); len(got.Items) != 0 {
			t.Fatalf("workflow migration restored a prior binding: %+v", got)
		}
	}
	var internalEvents, publicLeak int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE event_type='work_item.task_node_changed' AND NOT customer_visible AND customer_payload IS NULL
			AND payload->'data' ?& ARRAY['ownerId','previousNodeId','nodeId','workflowId','workflowRevision','workflowEpoch']),
		count(*) FILTER (WHERE customer_payload->'data' ? 'ownerNodeId' OR customer_payload->>'type'='work_item.task_node_changed')
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID).Scan(&internalEvents, &publicLeak))
	if internalEvents != 6 || publicLeak != 0 {
		t.Fatalf("node attachment audit/projection mismatch: internal=%d publicLeak=%d", internalEvents, publicLeak)
	}
}
