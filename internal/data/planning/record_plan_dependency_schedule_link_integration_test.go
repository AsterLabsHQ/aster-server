package planning_test

import (
	"net/http"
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

func TestRecordPlanDependencyScheduleLinkOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "schedule-link-toggle"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "流程和排期独立配置")
	must(t, err)
	configuration := projectfixture.NodeFlowDefinition()
	configuration.Types = append(configuration.Types, configmodel.ProjectWorkItemType{ID: "linked-task", Key: "linked-task", Name: "执行任务", IsTask: true})
	release := publishPlanTemplate(t, repo, actor, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
		Name: "流程和排期独立配置", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	create := func(typ, owner, title string) workitemmodel.Record {
		t.Helper()
		row, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typ, OwnerID: owner, Title: title}, "")
		must(t, err)
		return row
	}
	root := create("delivery", "", "主计划")
	source := create("linked-task", root.ID, "前置任务")
	taskTarget := create("linked-task", root.ID, "任务依赖后续")
	mixedTarget := create("linked-task", root.ID, "节点依赖后续")
	nodeID := "node:" + root.ID + ":build"
	rowID := func(record workitemmodel.Record) string { return "record:" + record.ID }
	const fs, ff = "finish_to_start", "finish_to_finish"
	linked, unlinked := true, false
	setTask := func(kind string, link *bool) int64 {
		t.Helper()
		result, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), project.ID, root.ID, taskTarget.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
			Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+taskTarget.ID), Set: []planningbiz.TaskDependency{{PredecessorID: source.ID, Kind: kind, ScheduleLinked: link}},
		})
		must(t, err)
		taskTarget.Revision = result.Revision
		return result.Revision
	}
	setMixed := func(link *bool) int64 {
		t.Helper()
		result, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(actor), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
			TargetID: rowID(mixedTarget), Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, rowID(mixedTarget)),
			Set: []planningbiz.PlanActivityDependency{{PredecessorID: nodeID, Kind: ff, ScheduleLinked: link}},
		})
		must(t, err)
		mixedTarget.Revision = result.Revision
		return result.Revision
	}
	assertProjected := func(taskLinked, mixedLinked bool) {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		foundTask, foundMixed := false, false
		for _, row := range plan.Rows {
			switch row.ID {
			case rowID(taskTarget):
				foundTask = len(row.TaskDependencies) == 1 && row.TaskDependencies[0].PredecessorID == source.ID && row.TaskDependencies[0].Kind == fs &&
					row.TaskDependencies[0].ScheduleLinked != nil && *row.TaskDependencies[0].ScheduleLinked == taskLinked
			case rowID(mixedTarget):
				foundMixed = len(row.ActivityDependencies) == 1 && row.ActivityDependencies[0].PredecessorID == nodeID && row.ActivityDependencies[0].Kind == ff &&
					row.ActivityDependencies[0].ScheduleLinked != nil && *row.ActivityDependencies[0].ScheduleLinked == mixedLinked
			}
		}
		if !foundTask || !foundMixed {
			t.Fatalf("expected projected runtime dependencies with schedule flags %t and %t: %+v", taskLinked, mixedLinked, plan)
		}
	}

	setTask(fs, nil)
	setMixed(nil)
	assertProjected(true, true)
	setTask(fs, &unlinked)
	setTask(ff, nil)
	taskRevision := setTask(fs, nil)
	mixedRevision := setMixed(&unlinked)
	if setTask(fs, nil) != taskRevision || setTask(fs, &unlinked) != taskRevision || setMixed(nil) != mixedRevision || setMixed(&unlinked) != mixedRevision {
		t.Fatal("an omitted value or unchanged flag advanced dependency revisions")
	}
	assertProjected(false, false)

	started, done := "in_progress", "done"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, taskTarget.ID, workitemtx.UpdateRecordTxInput{Revision: taskTarget.Revision, Status: &started})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	mixedTarget, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, mixedTarget.ID, workitemtx.UpdateRecordTxInput{Revision: mixedTarget.Revision, Status: &started})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, mixedTarget.ID, workitemtx.UpdateRecordTxInput{Revision: mixedTarget.Revision, Status: &done})
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")

	input := planningbiz.RecordPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"}
	preview := func() planningbiz.RecordPlanSchedulePreview {
		t.Helper()
		result, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(actor), project.ID, root.ID, input)
		must(t, err)
		return result
	}
	assertDates := func(proposed planningbiz.RecordPlanSchedulePreview, want string) {
		t.Helper()
		starts := make(map[string]string, len(proposed.Items))
		for _, item := range proposed.Items {
			starts[item.RowID] = item.Schedule.StartDate
		}
		if starts[rowID(taskTarget)] != want || starts[rowID(mixedTarget)] != want {
			t.Fatalf("expected both successors to start on %s: %+v", want, starts)
		}
	}
	withoutLinks := preview()
	assertDates(withoutLinks, "2026-12-07")
	setTask(fs, &linked)
	setMixed(&linked)
	assertProjected(true, true)
	var edits, countOnly, private int
	must(t, db.QueryRowContext(ctx, `SELECT count(*),
		count(*) FILTER (WHERE a.details=jsonb_build_object('setCount',1,'removeCount',0,'recordRevision',a.resource_revision)),
		count(*) FILTER (WHERE NOT o.customer_visible)
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.request_id)=($1,$2,$3)
		AND a.event_type IN ('work_item.task_dependencies_updated','work_item.plan_activity_dependencies_updated')`,
		actor.TenantID, project.ID, actor.RequestID).Scan(&edits, &countOnly, &private))
	if edits != 8 || countOnly != edits || private != edits {
		t.Fatalf("expected exactly eight internal count-only dependency events, got %d edits, %d count-only and %d private", edits, countOnly, private)
	}
	_, err = repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(actor), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: input, PreviewHash: withoutLinks.PreviewHash,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	assertDates(preview(), "2026-12-08")

	outside := create("linked-task", "", "计划外后续任务")
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id,project_id,task_id,predecessor_id,schedule_linked)
		VALUES ($1,$2,$3,$4,false)`, actor.TenantID, project.ID, outside.ID, source.ID)
	must(t, err)
	assertDates(preview(), "2026-12-08")
	_, err = db.ExecContext(ctx, `UPDATE task_dependencies SET schedule_linked=true WHERE (tenant_id,project_id,task_id,predecessor_id)=($1,$2,$3,$4)`,
		actor.TenantID, project.ID, outside.ID, source.ID)
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(actor), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
}
