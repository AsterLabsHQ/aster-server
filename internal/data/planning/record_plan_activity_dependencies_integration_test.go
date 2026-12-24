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
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanActivityDependenciesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "activity-edit"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "流程节点依赖空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "执行任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "内部任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "限制编辑任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "流程节点依赖项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(typeID, ownerID, name string) workitemmodel.Record {
		t.Helper()
		row, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: name}, "")
		must(t, err)
		return row
	}
	root := create("delivery", "", "交付计划")
	outside := create("delivery", "", "独立交付计划")
	first := create("public-task", root.ID, "第一任务")
	second := create("public-task", root.ID, "第二任务")
	hidden := create("private-task", root.ID, "内部任务")
	locked := create("locked-task", root.ID, "限制编辑任务")
	intakeID, buildID, shipID := "node:"+root.ID+":intake", "node:"+root.ID+":build", "node:"+root.ID+":ship"
	const ff = "finish_to_finish"
	const fs = "finish_to_start"
	set := func(actor testworld.Actor, target string, revision int64, pred, kind string) (planningbiz.RecordPlanActivityDependencyResult, error) {
		t.Helper()
		return repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(actor), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
			TargetID: target, Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, target), Set: []planningbiz.PlanActivityDependency{{PredecessorID: pred, Kind: kind}},
		})
	}
	_, err = set(editor, intakeID, root.Revision, shipID, ff)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	_, err = set(admin, intakeID, root.Revision, shipID, ff)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_cycle")
	_, err = set(editor, "record:"+second.ID, second.Revision, "node:"+outside.ID+":intake", ff)
	requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	_, err = set(editor, "record:"+locked.ID, locked.Revision, buildID, ff)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	_, err = set(editor, buildID, root.Revision, "record:"+hidden.ID, ff)
	requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")

	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, hidden.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+hidden.ID), Set: []planningbiz.TaskDependency{{PredecessorID: first.ID, Kind: ff}},
	})
	must(t, err)
	rootEdit, err := set(admin, buildID, root.Revision, "record:"+hidden.ID, ff)
	must(t, err)
	oldEditorRevision := planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+second.ID)
	taskEdit, err := set(admin, "record:"+second.ID, second.Revision, buildID, ff)
	must(t, err)
	if rootEdit.RecordID != root.ID || rootEdit.Revision != root.Revision+1 || taskEdit.RecordID != second.ID || taskEdit.Revision != second.Revision+1 {
		t.Fatalf("unexpected mixed edit revisions: root=%+v task=%+v", rootEdit, taskEdit)
	}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, first.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+first.ID), Set: []planningbiz.TaskDependency{{PredecessorID: second.ID, Kind: ff}},
	})
	requireDomainError(t, err, http.StatusConflict, "task_dependency_cycle")
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(editor), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: "record:" + second.ID, Revision: oldEditorRevision, Set: []planningbiz.PlanActivityDependency{{PredecessorID: buildID, Kind: ff}},
	})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	noOp, err := set(editor, "record:"+second.ID, taskEdit.Revision, buildID, ff)
	must(t, err)
	if noOp.RecordID != taskEdit.RecordID || noOp.Revision != taskEdit.Revision ||
		noOp.ActivityRevision != planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+second.ID) {
		t.Fatalf("identical patch changed revision: %+v", noOp)
	}
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	rows := make(map[string]planningbiz.RecordPlanRow, len(plan.Rows))
	for _, row := range plan.Rows {
		rows[row.ID] = row
	}
	build := rows[buildID]
	listed := rows["record:"+second.ID]
	linked := true
	if rows["record:"+hidden.ID].ID != "" || len(build.ActivityDependencies) != 0 || len(build.PredecessorIDs) != 1 || build.PredecessorIDs[0] != intakeID ||
		build.RecordRevision != rootEdit.Revision || !build.CanEditActivityDependencies || !listed.CanEditActivityDependencies || rows["record:"+locked.ID].CanEditActivityDependencies ||
		!reflect.DeepEqual(listed.ActivityDependencies, []planningbiz.PlanActivityDependency{{PredecessorID: buildID, Kind: ff, ScheduleLinked: &linked}}) {
		t.Fatalf("unexpected mixed dependency projection: build=%+v task=%+v locked=%+v", build, listed, rows["record:"+locked.ID])
	}
	var auditCount, outboxCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3)
		 AND event_type='work_item.plan_activity_dependencies_updated'
		 AND details=jsonb_build_object('setCount',1,'removeCount',0,'recordRevision',$4::bigint)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
		 AND event_type='work_item.plan_activity_dependencies_updated' AND NOT customer_visible)`,
		admin.TenantID, project.ID, second.ID, taskEdit.Revision).Scan(&auditCount, &outboxCount))
	if auditCount != 1 || outboxCount != 2 {
		t.Fatalf("expected one metadata-only audit and two private outbox events, found %d and %d", auditCount, outboxCount)
	}
	for _, reader := range []testworld.Actor{editor, admin} {
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(reader), project.ID, second.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
			return entry.Type == "work_item.plan_activity_dependencies_updated"
		})
		if index < 0 || string(history.Items[index].Data) != `{"removeCount":0,"setCount":1}` {
			t.Fatalf("plan activity dependency history mismatch for %s: %+v", reader.MemberID, history.Items)
		}
	}
	started := "in_progress"
	progress, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, second.ID, workitemtx.UpdateRecordTxInput{Revision: taskEdit.Revision, Status: &started})
	must(t, err)
	_, err = set(editor, "record:"+second.ID, progress.Revision, buildID, fs)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_predecessor_incomplete")
	removed, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(editor), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: "record:" + second.ID, Revision: planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+second.ID), Remove: []string{buildID},
	})
	must(t, err)
	if removed.Revision != progress.Revision+1 {
		t.Fatalf("removal did not advance task revision: %+v", removed)
	}
}
