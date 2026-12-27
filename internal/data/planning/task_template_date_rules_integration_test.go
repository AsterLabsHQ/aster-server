package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTaskTemplateDateRulesPinToGeneratedTasksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "模板日期规则")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:1], nil
	flow.Nodes[0].Restricted = true
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "子任务", IsTask: true})
	two, zero := 2, 0
	rules := []configmodel.TaskTemplateScheduleRule{
		{Source: configmodel.TaskTemplateScheduleEndpoint{NodeID: "intake"}, SourceDate: "finish", Target: configmodel.TaskTemplateScheduleEndpoint{TaskItemID: "proof"}, TargetDate: "start"},
		{Source: configmodel.TaskTemplateScheduleEndpoint{TaskItemID: "proof"}, SourceDate: "finish", Target: configmodel.TaskTemplateScheduleEndpoint{TaskItemID: "notify"}, TargetDate: "start"},
	}
	templates := []configmodel.TaskTemplate{{ID: "delivery-tasks", Name: "交付任务", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow", DefaultOnCreate: true,
		Items: []configmodel.TaskTemplateItem{{ID: "proof", Title: "准备材料", TypeID: "step", DurationWorkdays: &two, EstimateMinutes: &zero},
			{ID: "notify", Title: "发布通知", TypeID: "step"}}, ScheduleRules: rules}}
	projectTemplate, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{Name: "交付项目模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), projectTemplate.ID)
	must(t, err)
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), projectTemplate.ID, configmodel.SaveProjectTemplateDraftInput{
		Name: draft.Name, DraftRevision: draft.DraftRevision, Definition: &config, TaskTemplates: &templates,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), projectTemplate.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "交付实例", SpaceID: space.ID, TemplateID: projectTemplate.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(title string, selection *workitemmodel.CreateRecordTaskTemplateInput) workitemmodel.Record {
		t.Helper()
		parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			TaskTemplate: selection, RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
		must(t, err)
		return parent
	}
	read := func(rootID string) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, rootID)
		must(t, err)
		return plan
	}
	assertRules := func(plan planningbiz.RecordPlan, tasks []string, offset int) {
		t.Helper()
		if len(tasks) != 2 {
			t.Fatalf("expected two generated tasks, got %v", tasks)
		}
		want := []planningbiz.RecordPlanDateRule{
			{SourceRowID: "node:" + plan.RecordID + ":intake", SourceDate: "finish", TargetRowID: "record:" + tasks[0], TargetDate: "start", OffsetWorkdays: offset},
			{SourceRowID: "record:" + tasks[0], SourceDate: "finish", TargetRowID: "record:" + tasks[1], TargetDate: "start"},
		}
		if plan.DateRulesOverridden || len(plan.DateRules) != 2 || !slices.Contains(plan.DateRules, want[0]) || !slices.Contains(plan.DateRules, want[1]) {
			t.Fatalf("wrong pinned defaults for %s: %+v", plan.RecordID, plan.DateRules)
		}
	}
	updateRules := func(plan planningbiz.RecordPlan, rules *[]planningbiz.RecordPlanDateRule) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(admin), project.ID, plan.RecordID, planningbiz.UpdateRecordPlanDateRulesInput{
			RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: rules,
		})
		must(t, err)
	}
	old := create("旧版本项目工作项", nil)
	if old.TaskTemplateApplication == nil {
		t.Fatal("default task template was not applied")
	}
	oldIDs := old.TaskTemplateApplication.TaskIDs
	assertRules(read(old.ID), oldIDs, 0)
	published, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for index, rule := range published.TaskTemplates[0].ScheduleRules {
		if rule.Source.NodeID == "intake" {
			published.TaskTemplates[0].ScheduleRules[index].OffsetWorkdays = 1
		}
	}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(published))
	must(t, err)
	latest := create("新版本项目工作项", nil)
	if latest.TaskTemplateApplication == nil {
		t.Fatal("default task template was not applied after publication")
	}
	assertRules(read(latest.ID), latest.TaskTemplateApplication.TaskIDs, 1)
	assertRules(read(old.ID), oldIDs, 0)

	manual := create("手动套用的工作项", &workitemmodel.CreateRecordTaskTemplateInput{Skip: true})
	before := read(manual.ID)
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(editor), project.ID, manual.ID, templates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	if after := read(manual.ID); !reflect.DeepEqual(after, before) {
		t.Fatalf("forbidden template apply changed the instance: %+v", after)
	}
	updateRules(read(manual.ID), &[]planningbiz.RecordPlanDateRule{})
	result, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, manual.ID, templates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	replay, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, manual.ID, templates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(result.Items) != 2 || len(replay.Items) != 2 || replay.Items[0].ID != result.Items[0].ID {
		t.Fatalf("template retry should resolve the same tasks: %+v %+v", result, replay)
	}
	overridden := read(manual.ID)
	if !overridden.DateRulesOverridden || len(overridden.DateRules) != 0 {
		t.Fatalf("template materialization altered the explicit empty override: %+v", overridden.DateRules)
	}
	updateRules(overridden, nil)
	assertRules(read(manual.ID), []string{result.Items[0].ID, result.Items[1].ID}, 1)

	replayParent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "受限引用重试",
		TaskTemplate:    &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}}}, "")
	must(t, err)
	must(t, repo.BootstrapTenantAdmin(ctx, editor.TenantID, editor.MemberID))
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(editor), project.ID, replayParent.ID, templates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, replayParent.ID, workitemtx.UpdateRecordTxInput{Revision: read(replayParent.ID).RecordRevision,
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}}})
	must(t, err)
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(editor), project.ID, replayParent.ID, templates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")

	plan := read(old.ID)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, old.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: plan.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(plan),
		RecordPlanSettings: planningbiz.RecordPlanSettings{Revision: plan.Settings.Revision, NodeSchedules: []planning.RecordPlanNodeSchedule{{
			NodeID: "intake", Schedule: planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
		}}}})
	must(t, err)
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}}})
	must(t, err)
	preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, old.ID, planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-07", Direction: "forward", FixedRowIDs: []string{"node:" + old.ID + ":intake"},
	})
	must(t, err)
	var first, second planning.RecordPlanScheduleItem
	for _, item := range preview.Items {
		switch item.RowID {
		case "record:" + oldIDs[0]:
			first = item
		case "record:" + oldIDs[1]:
			second = item
		}
	}
	if !reflect.DeepEqual(first.Schedule, planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-10", EstimateMinutes: &zero}) ||
		first.BaseDurationWorkdays == nil || *first.BaseDurationWorkdays != two || second.Schedule.StartDate != "2026-12-11" {
		t.Fatalf("scheduler did not use inherited dates, baseline and work calendar: %+v", preview.Items)
	}
	task, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, oldIDs[1])
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, task.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, task.ID), true)
	must(t, err)
	if after := read(old.ID); len(after.DateRules) != 1 || after.DateRules[0].TargetRowID != "record:"+oldIDs[0] {
		t.Fatalf("archived task still participates in inherited dates: %+v", after.DateRules)
	}
}
