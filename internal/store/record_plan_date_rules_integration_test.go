package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanDateRuleAccessAndRestoreOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "计划日期规则")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Workflows[0].NodeFlow.ScheduleRules = []store.ProjectNodeScheduleRule{{
		SourceNodeID: "build", SourceDate: "finish", TargetNodeID: "verify", TargetDate: "start", OffsetWorkdays: 1,
	}}
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
		store.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "限制编辑任务", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "计划日期规则", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	create := func(typeID, ownerID, title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: typeID, OwnerID: ownerID, Title: title,
		}, "")
		must(t, err)
		return record
	}
	getPlan := func(actor store.Principal, recordID string) store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, recordID)
		must(t, err)
		return plan
	}
	update := func(actor store.Principal, recordID string, rules *[]store.RecordPlanDateRule) (store.UpdateRecordPlanDateRulesResult, error) {
		t.Helper()
		plan := getPlan(actor, recordID)
		return store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, actor, project.ID, recordID, store.UpdateRecordPlanDateRulesInput{
			RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: rules,
		})
	}

	empty := []store.RecordPlanDateRule{}
	root := create("delivery", "", "流程计划")
	locked := create("locked-task", root.ID, "只读任务")
	buildID, verifyID := "node:"+root.ID+":build", "node:"+root.ID+":verify"
	toLocked := []store.RecordPlanDateRule{{
		SourceRowID: buildID, SourceDate: "finish", TargetRowID: "record:" + locked.ID, TargetDate: "start",
	}}
	_, err = update(editor, root.ID, &toLocked)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = update(admin, root.ID, &toLocked)
	must(t, err)
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, locked.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, locked.ID)), http.StatusConflict, "record_delete_blocked")
	_, err = update(editor, root.ID, &empty)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = update(editor, root.ID, nil)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	if plan := getPlan(admin, root.ID); plan.Settings.FullRevision == nil || !plan.Settings.FullRevision.Valid() ||
		!plan.DateRulesOverridden || !slices.Equal(plan.DateRules, toLocked) {
		t.Fatalf("rejected edit changed the saved rule on a locked target: %+v", plan)
	}

	_, err = update(admin, root.ID, &empty)
	must(t, err)
	nested := create("locked-task", locked.ID, "上层计划引用的孙任务")
	toNested := []store.RecordPlanDateRule{{
		SourceRowID: buildID, SourceDate: "finish", TargetRowID: "record:" + nested.ID, TargetDate: "start",
	}}
	_, err = update(admin, root.ID, &toNested)
	must(t, err)
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, nested.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, nested.ID)), http.StatusConflict, "record_delete_blocked")
	_, err = update(admin, root.ID, &empty)
	must(t, err)
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, nested.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, nested.ID)))
	plan := getPlan(admin, root.ID)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanActivityDependenciesInput{
		TargetID: buildID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, buildID),
		Set: []store.PlanActivityDependency{{PredecessorID: verifyID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	_, err = update(admin, root.ID, nil)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	after := getPlan(admin, root.ID)
	if !after.DateRulesOverridden || len(after.DateRules) != 0 || after.Settings.Revision != plan.Settings.Revision {
		t.Fatalf("rejected restore changed the explicit empty override: %+v", after)
	}

	hiddenRoot := create("delivery", "", "含受限事项的流程计划")
	hidden := create("private-task", hiddenRoot.ID, "受限事项")
	privateRule := []store.RecordPlanDateRule{{
		SourceRowID: "record:" + hidden.ID, SourceDate: "finish",
		TargetRowID: "node:" + hiddenRoot.ID + ":ship", TargetDate: "start",
	}}
	saved, err := update(admin, hiddenRoot.ID, &privateRule)
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, hidden.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, hidden.ID), true)
	must(t, err)
	projected := getPlan(editor, hiddenRoot.ID)
	if projected.Truncated || len(projected.DateRules) != 0 || projected.DateRulesOverridden || projected.Settings.FullRevision != nil {
		t.Fatalf("plan projected an inaccessible archived rule: %+v", projected)
	}
	_, err = update(editor, hiddenRoot.ID, &empty)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = update(editor, hiddenRoot.ID, nil)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	if plan := getPlan(admin, hiddenRoot.ID); plan.Settings.Revision != saved.Revision {
		t.Fatalf("rejected replacement advanced plan revision to %d", plan.Settings.Revision)
	}
	_, err = update(admin, hiddenRoot.ID, nil)
	must(t, err)
	repaired := getPlan(admin, hiddenRoot.ID)
	if repaired.DateRulesOverridden || len(repaired.DateRules) != 1 || repaired.Settings.Revision != saved.Revision+1 {
		t.Fatalf("authorized repair did not restore the pinned preset: %+v", repaired)
	}

	taskOnly := create("locked-task", "", "默认状态流程的任务计划")
	first := create("locked-task", taskOnly.ID, "前置任务")
	second := create("locked-task", taskOnly.ID, "后续任务")
	taskRules := []store.RecordPlanDateRule{{
		SourceRowID: "record:" + first.ID, SourceDate: "finish",
		TargetRowID: "record:" + second.ID, TargetDate: "start", OffsetWorkdays: 1,
	}}
	_, err = update(admin, taskOnly.ID, &taskRules)
	must(t, err)
	unbound := getPlan(admin, taskOnly.ID)
	if !unbound.DateRulesOverridden || !slices.Equal(unbound.DateRules, taskRules) {
		t.Fatalf("task-only plan lost its persisted rules: %+v", unbound)
	}
	preview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, taskOnly.ID, store.RecordPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward",
	})
	must(t, err)
	index := slices.IndexFunc(preview.Items, func(item store.RecordPlanScheduleItem) bool { return item.RowID == "record:"+second.ID })
	if index < 0 || preview.Items[index].Schedule.StartDate != "2026-12-08" {
		t.Fatalf("task-only rule did not affect preview: %+v", preview)
	}
}
