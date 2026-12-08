package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestTaskTemplateNodeDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "工序模板访问组", MemberIDs: []string{owner.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "工序节点依赖配置")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, "issue-flow", "hidden-flow")
	config.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{}}
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "task", Key: "task", Name: "工序", IsTask: true},
		store.ProjectWorkItemType{ID: "hidden-task", Key: "hidden_task", Name: "受限工序", IsTask: true, ReadGroupIDs: []string{group.ID}},
		store.ProjectWorkItemType{ID: "done-task", Key: "done_task", Name: "已完成工序", IsTask: true,
			WorkflowIDs: []string{"done-flow"}, DefaultWorkflowID: "done-flow"})
	flowDefinition := config.Workflows[0].NodeFlow
	flowDefinition.Nodes = append(flowDefinition.Nodes, store.ProjectWorkflowNode{ID: "finance", Name: "核算", Completion: "any", RoleIDs: []string{"lead"}, Restricted: true})
	flowDefinition.Edges = append(flowDefinition.Edges, store.ProjectNodeEdge{From: "intake", To: "finance"})
	hiddenFlow := config.Workflows[0]
	hiddenFlow.ID, hiddenFlow.Key, hiddenFlow.Name = "hidden-flow", "hidden_flow", "受限工序流程"
	config.Workflows = append(config.Workflows, hiddenFlow)
	config.Workflows = append(config.Workflows, store.ProjectWorkflow{ID: "done-flow", Key: "done_flow", Name: "直接完成流程",
		InitialStatusID: "done", Statuses: []store.WorkflowStatus{{ID: "done", Name: "已完成", Category: "done"}}})
	const fs, ff = "finish_to_start", "finish_to_finish"
	unlinked, linked := false, true
	templates := []store.TaskTemplate{
		{ID: "generic", Name: "通用工序", ParentTypeID: "delivery", DefaultOnCreate: true,
			Items: []store.TaskTemplateItem{{ID: "generic-task", Title: "通用前置", TypeID: "task"}}},
		{ID: "scoped", Name: "交付工序", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow", DefaultOnCreate: true,
			Items: []store.TaskTemplateItem{{ID: "brief", Title: "准备材料", TypeID: "task", OwnerNodeID: "intake"},
				{ID: "verify", Title: "验证材料", TypeID: "task"}, {ID: "announce", Title: "发布通知", TypeID: "task"}},
			NodeDependencies: []store.TaskTemplateNodeDependency{
				{TaskItemID: "brief", NodeID: "intake", Direction: "task_before_node", Kind: fs, ScheduleLinked: &unlinked},
				{TaskItemID: "verify", NodeID: "review", Direction: "task_before_node", Kind: ff},
				{TaskItemID: "announce", NodeID: "review", Direction: "node_before_task", Kind: fs},
			}},
		{ID: "manual", Name: "复核工序", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow",
			Items:            []store.TaskTemplateItem{{ID: "proof", Title: "复核材料", TypeID: "task"}},
			NodeDependencies: []store.TaskTemplateNodeDependency{{TaskItemID: "proof", NodeID: "review", Direction: "task_before_node", Kind: ff, ScheduleLinked: &unlinked}}},
		{ID: "node-owned", Name: "节点内工序", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow",
			Items: []store.TaskTemplateItem{{ID: "proof", Title: "归档材料", TypeID: "task", OwnerNodeID: "review"}}},
		{ID: "restricted-node-owned", Name: "受限节点工序", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow",
			Items: []store.TaskTemplateItem{{ID: "proof", Title: "核算材料", TypeID: "task", OwnerNodeID: "finance"}}},
		{ID: "restricted-date-rule", Name: "受限节点日期规则", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow",
			Items: []store.TaskTemplateItem{{ID: "proof", Title: "计划核算材料", TypeID: "task"}},
			ScheduleRules: []store.TaskTemplateScheduleRule{{Source: store.TaskTemplateScheduleEndpoint{NodeID: "finance"}, SourceDate: "finish",
				Target: store.TaskTemplateScheduleEndpoint{TaskItemID: "proof"}, TargetDate: "start"}}},
		{ID: "already-done", Name: "完成工序", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow",
			Items:            []store.TaskTemplateItem{{ID: "proof", Title: "已有凭证", TypeID: "done-task"}},
			NodeDependencies: []store.TaskTemplateNodeDependency{{TaskItemID: "proof", NodeID: "intake", Direction: "task_before_node", Kind: fs}}},
		{ID: "scoped-hidden", Name: "受限范围默认工序", ParentTypeID: "delivery", ParentWorkflowID: "hidden-flow", DefaultOnCreate: true,
			Items: []store.TaskTemplateItem{{ID: "hidden", Title: "受限材料", TypeID: "hidden-task"}}},
		{ID: "cycle-on-overlay", Name: "顺序联动工序", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow",
			Items: []store.TaskTemplateItem{{ID: "bridge", Title: "复核后核算", TypeID: "task", OwnerNodeID: "finance"}},
			NodeDependencies: []store.TaskTemplateNodeDependency{
				{TaskItemID: "bridge", NodeID: "review", Direction: "node_before_task", Kind: fs},
				{TaskItemID: "bridge", NodeID: "finance", Direction: "task_before_node", Kind: fs},
			}},
	}
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{SpaceID: space.ID, Name: "工序项目模板", DraftOnly: true})
	must(t, err)
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(owner), template.ID)
	must(t, err)
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		Name: draft.Name, DraftRevision: draft.DraftRevision, Definition: &config, TaskTemplates: &templates,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "工序节点依赖项目", SpaceID: space.ID,
		TemplateID: template.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(title, workflow string, selection *store.CreateRecordTaskTemplateInput, key string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title, WorkflowID: workflow,
			TaskTemplate: selection, RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID}}}, key)
		must(t, err)
		return record
	}
	getFlow := func(record store.Record) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, record.ID)
		must(t, err)
		return flow
	}
	assertDependencies := func(record store.Record, rowID string, expected ...store.PlanActivityDependency) {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, owner, project.ID, record.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.ID == rowID && reflect.DeepEqual(row.ActivityDependencies, expected) {
				return
			}
		}
		t.Fatalf("expected %s dependencies %+v in %+v", rowID, expected, plan)
	}
	move := func(recordID, status string) (store.Record, error) {
		t.Helper()
		record, err := readWorkItemRecord(repo, ctx, owner, project.ID, recordID)
		must(t, err)
		return updateRecordForTest(repo, ctx, owner, project.ID, recordID, store.UpdateRecordInput{Revision: record.Revision, Status: &status})
	}
	complete := func(recordID string) {
		t.Helper()
		_, err := move(recordID, "in_progress")
		must(t, err)
		_, err = move(recordID, "done")
		must(t, err)
	}
	confirm := func(record store.Record, node string, revision store.RecordNodeRevision) (store.RecordNodeFlow, error) {
		return repo.ActOnRecordNode(ctx, owner, project.ID, record.ID, node, store.RecordNodeActionInput{Revision: revision, Attempt: 1, Action: "confirm"})
	}
	parent := create("自动交付工序", "", nil, "s71-create-parent")
	if parent.Revision != 1 || parent.TaskTemplateApplication == nil || parent.TaskTemplateApplication.TemplateID != "scoped" || len(parent.TaskTemplateApplication.TaskIDs) != 3 {
		t.Fatalf("wrong create receipt or unexpected revision: %+v", parent)
	}
	brief, verify, announce := parent.TaskTemplateApplication.TaskIDs[0], parent.TaskTemplateApplication.TaskIDs[1], parent.TaskTemplateApplication.TaskIDs[2]
	assertNodeTasks := func(actor store.Principal, record, nodeID string, ids ...string) {
		t.Helper()
		listed, err := store.PlanningForTest(repo).ListRecordNodeTasks(ctx, actor, project.ID, record, nodeID)
		must(t, err)
		got := make([]string, 0, len(listed.Items))
		for _, item := range listed.Items {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("node %s lists %v, want %v", nodeID, got, ids)
		}
	}
	assertNodeTasks(owner, parent.ID, "intake", brief)
	assertNodeTasks(owner, parent.ID, "review")
	flow := getFlow(parent)
	if len(flow.Attempts) != 0 || requireNodeState(t, flow, "intake", "waiting").Attempt != 0 {
		t.Fatalf("a held first node must have no attempt: %+v", flow)
	}
	var activationCount int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND project_id=$2
		AND resource_id=$3 AND event_type='work_item.node_activated'`, owner.TenantID, project.ID, parent.ID).Scan(&activationCount)
	must(t, err)
	if activationCount != 0 {
		t.Fatalf("held first node emitted activation before its task completed")
	}
	assertDependencies(parent, "node:"+parent.ID+":intake", store.PlanActivityDependency{PredecessorID: "record:" + brief, Kind: fs, ScheduleLinked: &unlinked})
	assertDependencies(parent, "node:"+parent.ID+":review", store.PlanActivityDependency{PredecessorID: "record:" + verify, Kind: ff, ScheduleLinked: &linked})
	assertDependencies(parent, "record:"+announce, store.PlanActivityDependency{PredecessorID: "node:" + parent.ID + ":review", Kind: fs, ScheduleLinked: &linked})
	_, err = confirm(parent, "intake", unrelatedNodeFixtureRevision)
	requireDomainError(t, err, http.StatusConflict, "node_not_active")
	_, err = move(announce, "in_progress")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	replayed := create("自动交付工序", "", nil, "s71-create-parent")
	if replayed.ID != parent.ID || !slices.Equal(replayed.TaskTemplateApplication.TaskIDs, parent.TaskTemplateApplication.TaskIDs) {
		t.Fatalf("parent replay created different work: %+v", replayed)
	}
	parentForEditor, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "编辑者创建预置节点任务"}, "")
	must(t, err)
	if parentForEditor.TaskTemplateApplication == nil || len(parentForEditor.TaskTemplateApplication.TaskIDs) != 3 {
		t.Fatalf("the atomic preset did not create tasks for an authorized creator: %+v", parentForEditor)
	}
	assertNodeTasks(editor, parentForEditor.ID, "intake", parentForEditor.TaskTemplateApplication.TaskIDs[0])
	complete(brief)
	flow = getFlow(parent)
	if flow.Revision != 2 || requireNodeState(t, flow, "intake", "active").Attempt != 1 {
		t.Fatalf("finishing the first task did not open the first attempt: %+v", flow)
	}
	flow, err = confirm(parent, "intake", requireNodeState(t, flow, "intake", "active").ActionRevision)
	must(t, err)
	reviewRevision := requireNodeState(t, flow, "review", "active").ActionRevision
	_, err = confirm(parent, "review", reviewRevision)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	complete(verify)
	_, err = confirm(parent, "review", reviewRevision)
	must(t, err)
	_, err = move(announce, "in_progress")
	must(t, err)

	removedParent := create("解除首节点前置", "", &store.CreateRecordTaskTemplateInput{ID: "scoped"}, "")
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, owner, project.ID, removedParent.ID, store.UpdateRecordPlanActivityDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, owner, project.ID, removedParent.ID, "node:"+removedParent.ID+":intake"), TargetID: "node:" + removedParent.ID + ":intake",
		Remove: []string{"record:" + removedParent.TaskTemplateApplication.TaskIDs[0]},
	})
	must(t, err)
	if opened := getFlow(removedParent); opened.Revision != 2 || requireNodeState(t, opened, "intake", "active").Attempt != 1 {
		t.Fatalf("removing a fresh parent's last start gate did not activate: %+v", opened)
	}
	readyParent := create("前置生成时已完成", "", &store.CreateRecordTaskTemplateInput{ID: "already-done"}, "")
	if opened := getFlow(readyParent); opened.Revision != 1 || requireNodeState(t, opened, "intake", "active").Attempt != 1 {
		t.Fatalf("a satisfied creation preset should start without a second revision: %+v", opened)
	}

	other := create("不同流程使用通用工序", "issue-flow", nil, "")
	if other.TaskTemplateApplication == nil || other.TaskTemplateApplication.TemplateID != "generic" {
		t.Fatalf("wrong workflow's default was not skipped: %+v", other)
	}
	visibleFallback, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "有可读的通用默认工序", WorkflowID: "hidden-flow"}, "")
	must(t, err)
	if visibleFallback.TaskTemplateApplication == nil || visibleFallback.TaskTemplateApplication.TemplateID != "generic" {
		t.Fatalf("unreadable scoped fallback blocked the readable generic fallback: %+v", visibleFallback)
	}
	_, err = store.PlanningForTest(repo).PreviewTaskTemplateSchedule(ctx, owner, project.ID, other.ID, "scoped", store.TaskTemplateScheduleInput{
		AnchorDate: "2026-11-26", ScheduleDirection: "forward",
	})
	requireDomainError(t, err, http.StatusConflict, "task_template_parent_workflow_mismatch")
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, other.ID, "scoped", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "task_template_parent_workflow_mismatch")

	existing := create("已启动的交付事项", "", &store.CreateRecordTaskTemplateInput{Skip: true}, "")
	fresh, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "编辑者创建带模板的交付事项",
	}, "")
	must(t, err)
	if fresh.TaskTemplateApplication == nil || len(fresh.TaskTemplateApplication.TaskIDs) != 3 {
		t.Fatalf("a fresh isolated template graph must remain usable by an editor: %+v", fresh.TaskTemplateApplication)
	}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "scoped", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_predecessor_incomplete")
	var children int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE tenant_id=$1 AND project_id=$2 AND owner_id=$3`,
		owner.TenantID, project.ID, existing.ID).Scan(&children)
	must(t, err)
	if children != 0 {
		t.Fatalf("rejected template left child tasks: %d", children)
	}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, existing.ID, "manual", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	manual, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "manual", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(manual.Items) != 1 || getFlow(existing).Revision != existing.Revision+1 {
		t.Fatalf("manual node dependency should advance parent exactly once: %+v", manual)
	}
	assertDependencies(existing, "node:"+existing.ID+":review", store.PlanActivityDependency{PredecessorID: "record:" + manual.Items[0].ID, Kind: ff, ScheduleLinked: &unlinked})
	repeated, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "manual", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(repeated.Items) != 1 || repeated.Items[0].ID != manual.Items[0].ID || getFlow(existing).Revision != existing.Revision+1 {
		t.Fatalf("manual replay duplicated application or advanced the parent: %+v", repeated)
	}
	overlay, err := store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, owner, project.ID, existing.ID, store.UpdateRecordPlanActivityDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, owner, project.ID, existing.ID, "node:"+existing.ID+":review"), TargetID: "node:" + existing.ID + ":review",
		Set: []store.PlanActivityDependency{{PredecessorID: "node:" + existing.ID + ":finance", Kind: ff}},
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "cycle-on-overlay", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_cycle")
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE tenant_id=$1 AND project_id=$2 AND owner_id=$3`,
		owner.TenantID, project.ID, existing.ID).Scan(&children)
	must(t, err)
	if children != 1 || getFlow(existing).Revision != overlay.Revision {
		t.Fatalf("runtime cycle left child tasks or advanced the parent: %d", children)
	}
	assertNodeTasks(owner, existing.ID, "finance")
	_, err = store.PlanningForTest(repo).PreviewTaskTemplateSchedule(ctx, editor, project.ID, existing.ID, "node-owned", store.TaskTemplateScheduleInput{
		AnchorDate: "2026-11-26", ScheduleDirection: "forward",
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, existing.ID, "node-owned", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = store.PlanningForTest(repo).PreviewTaskTemplateSchedule(ctx, editor, project.ID, existing.ID, "restricted-node-owned", store.TaskTemplateScheduleInput{
		AnchorDate: "2026-11-26", ScheduleDirection: "forward",
	})
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, existing.ID, "restricted-node-owned", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	restricted, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "restricted-node-owned", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(restricted.Items) != 1 {
		t.Fatalf("restricted preset did not create a task: %+v", restricted)
	}
	if _, err := readWorkItemRecord(repo, ctx, editor, project.ID, restricted.Items[0].ID); err != nil {
		t.Fatalf("fixture needs a normally visible child record: %v", err)
	}
	for _, retry := range []store.ApplyTaskTemplateInput{{}, {AnchorDate: "2026-11-26"}} {
		denied, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, existing.ID, "restricted-node-owned", retry)
		requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
		if len(denied.Items) != 0 {
			t.Fatalf("replay returned restricted application mapping: %+v", denied)
		}
	}
	allowedRetry, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "restricted-node-owned", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(allowedRetry.Items) != 1 || allowedRetry.Items[0].ID != restricted.Items[0].ID {
		t.Fatalf("authorized retry did not replay existing task: %+v", allowedRetry)
	}
	dateApplied, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "restricted-date-rule", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(dateApplied.Items) != 1 {
		t.Fatalf("restricted date rule did not create its child: %+v", dateApplied)
	}
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, dateApplied.Items[0].ID)
	must(t, err)
	deniedDateReplay, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, existing.ID, "restricted-date-rule", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")
	if len(deniedDateReplay.Items) != 0 {
		t.Fatalf("replay exposed a task bound by a restricted date rule: %+v", deniedDateReplay)
	}
	dateReplay, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "restricted-date-rule", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(dateReplay.Items) != 1 || dateReplay.Items[0].ID != dateApplied.Items[0].ID {
		t.Fatalf("authorized date rule application replay changed its child: %+v", dateReplay)
	}

	key := "s137-create-restricted-node-replay"
	createRestricted := store.CreateRecordInput{TypeID: "delivery", Title: "创建时套用受限节点工序",
		TaskTemplate:    &store.CreateRecordTaskTemplateInput{ID: "restricted-node-owned"},
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}},
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "admin")
	must(t, err)
	createdRestricted, err := createRecordForTest(repo, ctx, editor, project.ID, createRestricted, key)
	must(t, err)
	if createdRestricted.TaskTemplateApplication == nil || len(createdRestricted.TaskTemplateApplication.TaskIDs) != 1 {
		t.Fatalf("original create receipt did not return the authorized preset: %+v", createdRestricted)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	stillAuthorized, err := createRecordForTest(repo, ctx, editor, project.ID, createRestricted, key)
	must(t, err)
	if stillAuthorized.ID != createdRestricted.ID || !reflect.DeepEqual(stillAuthorized.TaskTemplateApplication, createdRestricted.TaskTemplateApplication) {
		t.Fatalf("create-only actor lost authorized retry metadata: %+v", stillAuthorized)
	}
	_, err = updateRecordForTest(repo, ctx, owner, project.ID, createdRestricted.ID, store.UpdateRecordInput{
		Revision: createdRestricted.Revision, RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	})
	must(t, err)
	redacted, err := createRecordForTest(repo, ctx, editor, project.ID, createRestricted, key)
	must(t, err)
	if redacted.ID != createdRestricted.ID || redacted.TaskTemplateApplication != nil {
		t.Fatalf("create replay leaked former restricted application metadata: %+v", redacted)
	}
	preview, err := store.PlanningForTest(repo).PreviewTaskTemplateSchedule(ctx, owner, project.ID, existing.ID, "node-owned", store.TaskTemplateScheduleInput{
		AnchorDate: "2026-11-26", ScheduleDirection: "forward",
	})
	must(t, err)
	if len(preview.Items) != 1 || preview.Items[0].OwnerNodeID != "review" {
		t.Fatalf("schedule preview lost template ownership: %+v", preview)
	}
	bound, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, existing.ID, "node-owned", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(bound.Items) != 1 || getFlow(existing).Revision != overlay.Revision {
		t.Fatalf("applying ownership-only template mutated the parent's dependency revision: %+v", bound)
	}
	assertNodeTasks(owner, existing.ID, "review", bound.Items[0].ID)
}
