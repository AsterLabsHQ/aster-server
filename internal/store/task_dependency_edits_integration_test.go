package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanTaskDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen", RequestID: "task-dependency-edit"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "依赖编辑空间")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
		store.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "受限编辑", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}},
	)
	draft, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "依赖编辑项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(typeID, ownerID, name string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: typeID, OwnerID: ownerID, Title: name}
		if typeID == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}}
		}
		row, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return row
	}
	root := create("delivery", "", "主计划")
	target := create("public-task", root.ID, "目标任务")
	predecessor := create("public-task", root.ID, "前置任务")
	locked := create("locked-task", root.ID, "需编辑权限")
	hidden := create("private-task", root.ID, "不可读任务")
	hiddenNested := create("public-task", hidden.ID, "不可读分支")
	outside := create("public-task", "", "计划之外")
	archived := create("public-task", root.ID, "已归档")
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies(tenant_id,project_id,task_id,predecessor_id)
		VALUES ($1,$2,$3,$4), ($1,$2,$3,$5)`, admin.TenantID, project.ID, target.ID, hidden.ID, outside.ID)
	must(t, err)
	updateAs := func(actor store.Principal, row store.Record, set []store.TaskDependency, remove []string) (store.RecordPlanTaskDependencyResult, error) {
		return store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, actor, project.ID, root.ID, row.ID,
			store.UpdateRecordPlanTaskDependenciesInput{Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+row.ID), Set: set, Remove: remove})
	}
	update := func(row store.Record, set []store.TaskDependency, remove []string) (store.RecordPlanTaskDependencyResult, error) {
		return updateAs(editor, row, set, remove)
	}
	topologyAdmin := admin
	topologyAdmin.RequestID = editor.RequestID
	ff := store.TaskDependency{PredecessorID: predecessor.ID, Kind: "finish_to_finish"}
	fs := store.TaskDependency{PredecessorID: predecessor.ID, Kind: "finish_to_start"}
	_, err = update(locked, []store.TaskDependency{ff}, nil)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = update(root, nil, nil)
	requireDomainError(t, err, http.StatusNotFound, "task_dependency_endpoint_not_found")
	for _, endpoint := range []store.Record{root, hidden, hiddenNested, outside, archived} {
		_, err = update(target, []store.TaskDependency{{PredecessorID: endpoint.ID, Kind: fs.Kind}}, nil)
		requireDomainError(t, err, http.StatusNotFound, "task_dependency_endpoint_not_found")
		_, err = update(target, nil, []string{endpoint.ID})
		requireDomainError(t, err, http.StatusNotFound, "task_dependency_endpoint_not_found")
	}
	_, err = update(target, []store.TaskDependency{ff}, []string{predecessor.ID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_dependency")
	_, err = update(target, []store.TaskDependency{{PredecessorID: target.ID, Kind: ff.Kind}}, nil)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_dependency")
	_, err = update(target, []store.TaskDependency{{PredecessorID: predecessor.ID, Kind: "start_to_finish"}}, nil)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_dependency")

	// A hidden path in the project graph still prevents a cycle.
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies(tenant_id,project_id,task_id,predecessor_id)
		VALUES ($1,$2,$3,$4), ($1,$2,$4,$5)`, admin.TenantID, project.ID, predecessor.ID, hiddenNested.ID, target.ID)
	must(t, err)
	_, err = update(target, []store.TaskDependency{ff}, nil)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	_, err = updateAs(topologyAdmin, target, []store.TaskDependency{ff}, nil)
	requireDomainError(t, err, http.StatusConflict, "task_dependency_cycle")
	_, err = db.ExecContext(ctx, `DELETE FROM task_dependencies WHERE (tenant_id,project_id,task_id,predecessor_id)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, predecessor.ID, hiddenNested.ID)
	must(t, err)

	oldEditorRevision := planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+target.ID)
	changed, err := updateAs(topologyAdmin, target, []store.TaskDependency{ff}, nil)
	must(t, err)
	if changed.TaskID != target.ID || changed.Revision != target.Revision+1 {
		t.Fatalf("changed dependency returned unexpected revision: %+v", changed)
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, editor, project.ID, root.ID, target.ID,
		store.UpdateRecordPlanTaskDependenciesInput{Revision: oldEditorRevision, Set: []store.TaskDependency{fs}})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	target.Revision = changed.Revision
	unchanged, err := update(target, []store.TaskDependency{ff}, []string{locked.ID})
	must(t, err)
	if unchanged.TaskID != changed.TaskID || unchanged.Revision != changed.Revision ||
		unchanged.ActivityRevision != planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+target.ID) {
		t.Fatalf("no-op changed result: %+v instead of %+v", unchanged, changed)
	}
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, editor, project.ID, root.ID)
	must(t, err)
	index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.RecordID == target.ID })
	lockedIndex := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.RecordID == locked.ID })
	linked := true
	expected := store.TaskDependency{PredecessorID: ff.PredecessorID, Kind: ff.Kind, ScheduleLinked: &linked}
	if index < 0 || !reflect.DeepEqual(plan.Rows[index].TaskDependencies, []store.TaskDependency{expected}) ||
		!slices.Equal(plan.Rows[index].PredecessorIDs, []string{"record:" + predecessor.ID}) || plan.Rows[index].RecordRevision != changed.Revision {
		t.Fatalf("plan did not show the permitted typed edge and revision: %+v", plan)
	}
	if !plan.CanEdit || !plan.Rows[index].CanEditTaskDependencies || lockedIndex < 0 || plan.Rows[lockedIndex].CanEditTaskDependencies {
		t.Fatalf("task dependency editing capability did not reflect the target's current edit policy: %+v", plan)
	}

	// Status transitions are exercised separately by the runtime tests. Set the
	// target state directly here so existing unfinished links remain in place.
	_, err = db.ExecContext(ctx, `UPDATE records SET status='in_progress' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, target.ID)
	must(t, err)
	_, err = update(target, []store.TaskDependency{fs}, nil)
	requireDomainError(t, err, http.StatusConflict, "task_dependency_predecessor_incomplete")
	_, err = db.ExecContext(ctx, `UPDATE records SET status='done' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, target.ID)
	must(t, err)
	_, err = updateAs(topologyAdmin, target, []store.TaskDependency{{PredecessorID: locked.ID, Kind: ff.Kind}}, nil)
	requireDomainError(t, err, http.StatusConflict, "task_dependency_predecessor_incomplete")
	_, err = db.ExecContext(ctx, `UPDATE records SET status='done' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, predecessor.ID)
	must(t, err)
	changed, err = update(target, []store.TaskDependency{fs}, nil)
	must(t, err)
	target.Revision = changed.Revision
	final, err := update(target, nil, []string{predecessor.ID})
	must(t, err)
	if final.Revision != changed.Revision+1 {
		t.Fatalf("removing the visible edge returned the wrong revision: %+v", final)
	}

	var edges, audited, emitted, safeAudit int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM task_dependencies WHERE (tenant_id,project_id,task_id)=($1,$2,$3)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3::uuid::text)
		 AND event_type='work_item.task_dependencies_updated' AND request_id='task-dependency-edit'),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
		 AND event_type='work_item.task_dependencies_updated' AND customer_visible=false),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3::uuid::text)
		 AND event_type='work_item.task_dependencies_updated' AND resource_revision=$4
		 AND details=jsonb_build_object('setCount',0,'removeCount',1,'recordRevision',$4))`,
		admin.TenantID, project.ID, target.ID, final.Revision).Scan(&edges, &audited, &emitted, &safeAudit))
	if edges != 2 || audited != 3 || emitted != 3 || safeAudit != 1 {
		t.Fatalf("edge preservation or internal audit mismatch: %d, %d, %d, %d", edges, audited, emitted, safeAudit)
	}

	left := create("public-task", root.ID, "并发任务甲")
	right := create("public-task", root.ID, "并发任务乙")
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	add := func(target, source store.Record) {
		<-start
		_, err := updateAs(topologyAdmin, target, []store.TaskDependency{{PredecessorID: source.ID, Kind: ff.Kind}}, nil)
		outcomes <- err
	}
	go add(left, right)
	go add(right, left)
	close(start)
	first, second := <-outcomes, <-outcomes
	if first == nil {
		first, second = second, first
	}
	must(t, second)
	requireDomainError(t, first, http.StatusConflict, "task_dependency_cycle")
}
