package planning_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanScheduleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	scheduler := admin
	scheduler.RequestID = "plan-reschedule"
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "重排配置")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types[0].IsTask = true
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "限制编辑任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "计划表重排", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(typeID, ownerID, title string, schedule *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: typeID, OwnerID: ownerID, Title: title, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "", "主计划任务", nil)
	first := create("public-task", root.ID, "第一项任务", nil)
	second := create("public-task", root.ID, "第二项任务", nil)
	lockedSchedule := &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}
	locked := create("locked-task", root.ID, "固定任务", lockedSchedule)

	estimate := 120
	milestones := []planning.RecordPlanMilestone{{ID: "launch", Title: "交付", Date: "2026-12-18"}}
	settings, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID), RecordPlanSettings: planningbiz.RecordPlanSettings{
			NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: planningbiz.Schedule{EstimateMinutes: &estimate}}},
			Milestones:    milestones,
		},
	})
	must(t, err)
	buildID := "node:" + root.ID + ":build"
	mixed, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: "record:" + first.ID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+first.ID),
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: buildID, Kind: "finish_to_start"}},
	})
	must(t, err)
	taskLink, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, second.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+second.ID), Set: []planningbiz.TaskDependency{{PredecessorID: first.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	removed := create("public-task", root.ID, "移入回收站的后续任务", nil)
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, removed.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+removed.ID), Set: []planningbiz.TaskDependency{{PredecessorID: first.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, removed.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, removed.ID)))

	input := planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-07", Direction: "forward",
		Durations:   []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + first.ID, Workdays: 2}},
		FixedRowIDs: []string{"record:" + locked.ID},
	}
	withoutFixed := input
	withoutFixed.FixedRowIDs = nil
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, withoutFixed)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	before, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	must(t, err)
	apply := func(actor testworld.Actor, request planningbiz.RecordPlanScheduleInput, hash string) (planningbiz.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(actor), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: request, PreviewHash: hash,
		})
	}
	_, err = apply(editor, input, before.PreviewHash)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	changedInput := input
	changedInput.AnchorDate = "2026-12-08"
	_, err = apply(scheduler, changedInput, before.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	calendar, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}},
	})
	must(t, err)
	_, err = apply(scheduler, input, before.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	current, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	must(t, err)
	items := make(map[string]planning.RecordPlanScheduleItem, len(current.Items))
	for _, item := range current.Items {
		items[item.RowID] = item
	}
	intake := items["node:"+root.ID+":intake"]
	linkTarget := items["record:"+first.ID]
	ffTarget := items["record:"+second.ID]
	fixed := items["record:"+locked.ID]
	rootTask := items["record:"+root.ID]
	ship := items["node:"+root.ID+":ship"]
	if len(items) != 9 || current.CalendarRevision != calendar.Revision || current.RecordRevision != root.Revision || current.PlanRevision != settings.Revision ||
		intake.Schedule.EstimateMinutes == nil || *intake.Schedule.EstimateMinutes != estimate ||
		items[buildID].Schedule.StartDate != "2026-12-09" ||
		linkTarget.Schedule.StartDate != "2026-12-10" || linkTarget.Schedule.DueDate != "2026-12-11" ||
		ffTarget.Schedule.StartDate != "2026-12-11" || !fixed.Fixed || fixed.Changed ||
		ship.Schedule.DueDate != "2026-12-10" || rootTask.Schedule.DueDate != ship.Schedule.DueDate {
		t.Fatalf("unexpected proposed schedule: %+v", current)
	}
	result, err := apply(scheduler, input, current.PreviewHash)
	must(t, err)
	if result.ChangedCount != 8 || result.RecordRevision != root.Revision+1 || result.PlanRevision != settings.Revision+1 || result.CalendarRevision != calendar.Revision {
		t.Fatalf("task, root and node changes did not advance expected revisions: %+v", result)
	}
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	taskRevisions := map[string]int64{first.ID: mixed.Revision + 1, second.ID: taskLink.Revision + 1, locked.ID: locked.Revision}
	for _, row := range plan.Rows {
		schedule := items[row.ID].Schedule
		if revision, exists := taskRevisions[row.RecordID]; exists && (row.RecordRevision != revision || !reflect.DeepEqual(row.Schedule, &schedule)) {
			t.Fatalf("task revision or schedule does not match preview: %+v", row)
		}
	}
	if !reflect.DeepEqual(plan.Settings.Milestones, milestones) || len(plan.Settings.NodeSchedules) != 5 {
		t.Fatalf("node settings or preserved milestones did not match: %+v", plan.Settings)
	}
	_, err = apply(scheduler, input, current.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	noOp, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	must(t, err)
	untouched, err := apply(scheduler, input, noOp.PreviewHash)
	must(t, err)
	if untouched.ChangedCount != 0 || untouched.RecordRevision != result.RecordRevision || untouched.PlanRevision != result.PlanRevision {
		t.Fatalf("unchanged reschedule wrote a revision: %+v", untouched)
	}
	var tasks, plans int
	var plannedAt int64
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,request_id)=($1,$2,$3)
			AND event_type='work_item.schedule_changed'),
		(SELECT count(*) FROM event_outbox o JOIN audit_events a ON a.id=o.event_id
			WHERE (o.tenant_id,o.project_id)=($1,$2) AND o.event_type='work_item.plan_updated'
			AND a.resource_revision=$4 AND NOT o.customer_visible),
		(SELECT record_revision FROM record_plan_revisions WHERE (tenant_id,project_id,record_id,revision)=($1,$2,$5,$4))`,
		admin.TenantID, project.ID, scheduler.RequestID, result.PlanRevision, root.ID).Scan(&tasks, &plans, &plannedAt))
	if tasks != 3 || plans != 1 || plannedAt != result.RecordRevision {
		t.Fatalf("ordinary events or post-change root revision missing: %d %d %d", tasks, plans, plannedAt)
	}

	outside := create("public-task", "", "计划之外的后续任务", nil)
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies(tenant_id,project_id,task_id,predecessor_id)
		VALUES ($1,$2,$3,$4)`, admin.TenantID, project.ID, outside.ID, first.ID)
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, outside.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, outside.ID), true)
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	must(t, err)

	nestedRoot := create("delivery", root.ID, "有独立节点的子任务", nil)
	nestedTarget := create("public-task", nestedRoot.ID, "子流程的后续任务", nil)
	nestedNodeID := "node:" + nestedRoot.ID + ":build"
	nestedLink, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, nestedRoot.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: "record:" + nestedTarget.ID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, nestedRoot.ID, "record:"+nestedTarget.ID),
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: nestedNodeID, Kind: "finish_to_start"}},
	})
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, nestedRoot.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: "record:" + nestedTarget.ID, Revision: nestedLink.ActivityRevision, Remove: []string{nestedNodeID},
	})
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	must(t, err)

	hidden := create("private-task", root.ID, "无权限分支", nil)
	create("public-task", hidden.ID, "隐藏父项下的任务", nil)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	_, err = apply(editor, input, noOp.PreviewHash)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
