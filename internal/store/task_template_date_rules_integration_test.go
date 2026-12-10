package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestTaskTemplateDateRulesPinToGeneratedTasksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "模板日期规则")
	must(t, err)
	config := nodeFlowConfiguration()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:1], nil
	flow.Nodes[0].Restricted = true
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "step", Key: "step", Name: "子任务", IsTask: true})
	two, zero := 2, 0
	rules := []store.TaskTemplateScheduleRule{
		{Source: store.TaskTemplateScheduleEndpoint{NodeID: "intake"}, SourceDate: "finish", Target: store.TaskTemplateScheduleEndpoint{TaskItemID: "proof"}, TargetDate: "start"},
		{Source: store.TaskTemplateScheduleEndpoint{TaskItemID: "proof"}, SourceDate: "finish", Target: store.TaskTemplateScheduleEndpoint{TaskItemID: "notify"}, TargetDate: "start"},
	}
	templates := []store.TaskTemplate{{ID: "delivery-tasks", Name: "交付任务", ParentTypeID: "delivery", ParentWorkflowID: "delivery-flow", DefaultOnCreate: true,
		Items: []store.TaskTemplateItem{{ID: "proof", Title: "准备材料", TypeID: "step", DurationWorkdays: &two, EstimateMinutes: &zero},
			{ID: "notify", Title: "发布通知", TypeID: "step"}}, ScheduleRules: rules}}
	projectTemplate, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "交付项目模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(admin), projectTemplate.ID)
	must(t, err)
	draft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), projectTemplate.ID, store.SaveProjectTemplateDraftInput{
		Name: draft.Name, DraftRevision: draft.DraftRevision, Definition: &config, TaskTemplates: &templates,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), projectTemplate.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "交付实例", SpaceID: space.ID, TemplateID: projectTemplate.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(title string, selection *store.CreateRecordTaskTemplateInput) store.Record {
		t.Helper()
		parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			TaskTemplate: selection, RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
		must(t, err)
		return parent
	}
	read := func(rootID string) store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, rootID)
		must(t, err)
		return plan
	}
	assertRules := func(plan store.RecordPlan, tasks []string, offset int) {
		t.Helper()
		if len(tasks) != 2 {
			t.Fatalf("expected two generated tasks, got %v", tasks)
		}
		want := []store.RecordPlanDateRule{
			{SourceRowID: "node:" + plan.RecordID + ":intake", SourceDate: "finish", TargetRowID: "record:" + tasks[0], TargetDate: "start", OffsetWorkdays: offset},
			{SourceRowID: "record:" + tasks[0], SourceDate: "finish", TargetRowID: "record:" + tasks[1], TargetDate: "start"},
		}
		if plan.DateRulesOverridden || len(plan.DateRules) != 2 || !slices.Contains(plan.DateRules, want[0]) || !slices.Contains(plan.DateRules, want[1]) {
			t.Fatalf("wrong pinned defaults for %s: %+v", plan.RecordID, plan.DateRules)
		}
	}
	updateRules := func(plan store.RecordPlan, rules *[]store.RecordPlanDateRule) {
		t.Helper()
		_, err := store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, admin, project.ID, plan.RecordID, store.UpdateRecordPlanDateRulesInput{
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
	published, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for index, rule := range published.TaskTemplates[0].ScheduleRules {
		if rule.Source.NodeID == "intake" {
			published.TaskTemplates[0].ScheduleRules[index].OffsetWorkdays = 1
		}
	}
	_, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, published)
	must(t, err)
	latest := create("新版本项目工作项", nil)
	if latest.TaskTemplateApplication == nil {
		t.Fatal("default task template was not applied after publication")
	}
	assertRules(read(latest.ID), latest.TaskTemplateApplication.TaskIDs, 1)
	assertRules(read(old.ID), oldIDs, 0)

	manual := create("手动套用的工作项", &store.CreateRecordTaskTemplateInput{Skip: true})
	before := read(manual.ID)
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, manual.ID, templates[0].ID, store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	if after := read(manual.ID); !reflect.DeepEqual(after, before) {
		t.Fatalf("forbidden template apply changed the instance: %+v", after)
	}
	updateRules(read(manual.ID), &[]store.RecordPlanDateRule{})
	result, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, manual.ID, templates[0].ID, store.ApplyTaskTemplateInput{})
	must(t, err)
	replay, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, manual.ID, templates[0].ID, store.ApplyTaskTemplateInput{})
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

	replayParent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "受限引用重试",
		TaskTemplate:    &store.CreateRecordTaskTemplateInput{Skip: true},
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}}}, "")
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, editor.TenantID, editor.MemberID))
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, replayParent.ID, templates[0].ID, store.ApplyTaskTemplateInput{})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, replayParent.ID, store.UpdateRecordInput{Revision: read(replayParent.ID).RecordRevision,
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}}})
	must(t, err)
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, replayParent.ID, templates[0].ID, store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "record_node_task_not_found")

	plan := read(old.ID)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, old.ID, store.UpdateRecordPlanInput{RecordRevision: plan.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(plan),
		RecordPlanSettings: store.RecordPlanSettings{Revision: plan.Settings.Revision, NodeSchedules: []store.RecordPlanNodeSchedule{{
			NodeID: "intake", Schedule: store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
		}}}})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}}})
	must(t, err)
	preview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, old.ID, store.RecordPlanScheduleInput{
		AnchorDate: "2026-12-07", Direction: "forward", FixedRowIDs: []string{"node:" + old.ID + ":intake"},
	})
	must(t, err)
	var first, second store.RecordPlanScheduleItem
	for _, item := range preview.Items {
		switch item.RowID {
		case "record:" + oldIDs[0]:
			first = item
		case "record:" + oldIDs[1]:
			second = item
		}
	}
	if !reflect.DeepEqual(first.Schedule, store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-10", EstimateMinutes: &zero}) ||
		first.BaseDurationWorkdays == nil || *first.BaseDurationWorkdays != two || second.Schedule.StartDate != "2026-12-11" {
		t.Fatalf("scheduler did not use inherited dates, baseline and work calendar: %+v", preview.Items)
	}
	task, err := readWorkItemRecord(repo, ctx, admin, project.ID, oldIDs[1])
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, task.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, task.ID), true)
	must(t, err)
	if after := read(old.ID); len(after.DateRules) != 1 || after.DateRules[0].TargetRowID != "record:"+oldIDs[0] {
		t.Fatalf("archived task still participates in inherited dates: %+v", after.DateRules)
	}
}
