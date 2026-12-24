package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanTaskDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "task-dependency-edit"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "依赖编辑空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "受限编辑", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "依赖编辑项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(typeID, ownerID, name string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: name}
		if typeID == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}}
		}
		row, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, input, "")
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
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies(tenant_id,project_id,task_id,predecessor_id)
		VALUES ($1,$2,$3,$4), ($1,$2,$3,$5)`, admin.TenantID, project.ID, target.ID, hidden.ID, outside.ID)
	must(t, err)
	updateAs := func(actor testworld.Actor, row workitemmodel.Record, set []planningbiz.TaskDependency, remove []string) (planningbiz.RecordPlanTaskDependencyResult, error) {
		return repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), project.ID, root.ID, row.ID,
			planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+row.ID), Set: set, Remove: remove})
	}
	update := func(row workitemmodel.Record, set []planningbiz.TaskDependency, remove []string) (planningbiz.RecordPlanTaskDependencyResult, error) {
		return updateAs(editor, row, set, remove)
	}
	topologyAdmin := admin
	topologyAdmin.RequestID = editor.RequestID
	ff := planningbiz.TaskDependency{PredecessorID: predecessor.ID, Kind: "finish_to_finish"}
	fs := planningbiz.TaskDependency{PredecessorID: predecessor.ID, Kind: "finish_to_start"}
	_, err = update(locked, []planningbiz.TaskDependency{ff}, nil)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = update(root, nil, nil)
	requireDomainError(t, err, http.StatusNotFound, "task_dependency_endpoint_not_found")
	for _, endpoint := range []workitemmodel.Record{root, hidden, hiddenNested, outside, archived} {
		_, err = update(target, []planningbiz.TaskDependency{{PredecessorID: endpoint.ID, Kind: fs.Kind}}, nil)
		requireDomainError(t, err, http.StatusNotFound, "task_dependency_endpoint_not_found")
		_, err = update(target, nil, []string{endpoint.ID})
		requireDomainError(t, err, http.StatusNotFound, "task_dependency_endpoint_not_found")
	}
	_, err = update(target, []planningbiz.TaskDependency{ff}, []string{predecessor.ID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_dependency")
	_, err = update(target, []planningbiz.TaskDependency{{PredecessorID: target.ID, Kind: ff.Kind}}, nil)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_dependency")
	_, err = update(target, []planningbiz.TaskDependency{{PredecessorID: predecessor.ID, Kind: "start_to_finish"}}, nil)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_dependency")

	// A hidden path in the project graph still prevents a cycle.
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies(tenant_id,project_id,task_id,predecessor_id)
		VALUES ($1,$2,$3,$4), ($1,$2,$4,$5)`, admin.TenantID, project.ID, predecessor.ID, hiddenNested.ID, target.ID)
	must(t, err)
	_, err = update(target, []planningbiz.TaskDependency{ff}, nil)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	_, err = updateAs(topologyAdmin, target, []planningbiz.TaskDependency{ff}, nil)
	requireDomainError(t, err, http.StatusConflict, "task_dependency_cycle")
	_, err = db.ExecContext(ctx, `DELETE FROM task_dependencies WHERE (tenant_id,project_id,task_id,predecessor_id)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, predecessor.ID, hiddenNested.ID)
	must(t, err)

	oldEditorRevision := planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+target.ID)
	changed, err := updateAs(topologyAdmin, target, []planningbiz.TaskDependency{ff}, nil)
	must(t, err)
	if changed.TaskID != target.ID || changed.Revision != target.Revision+1 {
		t.Fatalf("changed dependency returned unexpected revision: %+v", changed)
	}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(editor), project.ID, root.ID, target.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: oldEditorRevision, Set: []planningbiz.TaskDependency{fs}})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	target.Revision = changed.Revision
	unchanged, err := update(target, []planningbiz.TaskDependency{ff}, []string{locked.ID})
	must(t, err)
	if unchanged.TaskID != changed.TaskID || unchanged.Revision != changed.Revision ||
		unchanged.ActivityRevision != planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+target.ID) {
		t.Fatalf("no-op changed result: %+v instead of %+v", unchanged, changed)
	}
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.RecordID == target.ID })
	lockedIndex := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.RecordID == locked.ID })
	linked := true
	expected := planningbiz.TaskDependency{PredecessorID: ff.PredecessorID, Kind: ff.Kind, ScheduleLinked: &linked}
	if index < 0 || !reflect.DeepEqual(plan.Rows[index].TaskDependencies, []planningbiz.TaskDependency{expected}) ||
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
	_, err = update(target, []planningbiz.TaskDependency{fs}, nil)
	requireDomainError(t, err, http.StatusConflict, "task_dependency_predecessor_incomplete")
	_, err = db.ExecContext(ctx, `UPDATE records SET status='done' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, target.ID)
	must(t, err)
	_, err = updateAs(topologyAdmin, target, []planningbiz.TaskDependency{{PredecessorID: locked.ID, Kind: ff.Kind}}, nil)
	requireDomainError(t, err, http.StatusConflict, "task_dependency_predecessor_incomplete")
	_, err = db.ExecContext(ctx, `UPDATE records SET status='done' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, predecessor.ID)
	must(t, err)
	changed, err = update(target, []planningbiz.TaskDependency{fs}, nil)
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
	for _, reader := range []testworld.Actor{editor, admin} {
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(reader), project.ID, target.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
			return entry.Type == "work_item.task_dependencies_updated"
		})
		if index < 0 || string(history.Items[index].Data) != `{"removeCount":1,"setCount":0}` {
			t.Fatalf("task dependency history mismatch for %s: %+v", reader.MemberID, history.Items)
		}
	}

	left := create("public-task", root.ID, "并发任务甲")
	right := create("public-task", root.ID, "并发任务乙")
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	add := func(target, source workitemmodel.Record) {
		<-start
		_, err := updateAs(topologyAdmin, target, []planningbiz.TaskDependency{{PredecessorID: source.ID, Kind: ff.Kind}}, nil)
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
