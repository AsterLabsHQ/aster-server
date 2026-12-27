package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanDateRuleAccessAndRestoreOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "计划日期规则")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.ScheduleRules = []configmodel.ProjectNodeScheduleRule{{
		SourceNodeID: "build", SourceDate: "finish", TargetNodeID: "verify", TargetDate: "start", OffsetWorkdays: 1,
	}}
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "限制编辑任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "计划日期规则", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	create := func(typeID, ownerID, title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: typeID, OwnerID: ownerID, Title: title,
		}, "")
		must(t, err)
		return record
	}
	getPlan := func(actor testworld.Actor, recordID string) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, recordID)
		must(t, err)
		return plan
	}
	update := func(actor testworld.Actor, recordID string, rules *[]planningbiz.RecordPlanDateRule) (planningbiz.UpdateRecordPlanDateRulesResult, error) {
		t.Helper()
		plan := getPlan(actor, recordID)
		return repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(actor), project.ID, recordID, planningbiz.UpdateRecordPlanDateRulesInput{
			RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: rules,
		})
	}

	empty := []planningbiz.RecordPlanDateRule{}
	root := create("delivery", "", "流程计划")
	locked := create("locked-task", root.ID, "只读任务")
	buildID, verifyID := "node:"+root.ID+":build", "node:"+root.ID+":verify"
	toLocked := []planningbiz.RecordPlanDateRule{{
		SourceRowID: buildID, SourceDate: "finish", TargetRowID: "record:" + locked.ID, TargetDate: "start",
	}}
	_, err = update(editor, root.ID, &toLocked)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = update(admin, root.ID, &toLocked)
	must(t, err)
	requireDomainError(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, locked.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, locked.ID)), http.StatusConflict, "record_delete_blocked")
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
	toNested := []planningbiz.RecordPlanDateRule{{
		SourceRowID: buildID, SourceDate: "finish", TargetRowID: "record:" + nested.ID, TargetDate: "start",
	}}
	_, err = update(admin, root.ID, &toNested)
	must(t, err)
	requireDomainError(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, nested.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, nested.ID)), http.StatusConflict, "record_delete_blocked")
	_, err = update(admin, root.ID, &empty)
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, nested.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, nested.ID)))
	plan := getPlan(admin, root.ID)
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: buildID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, buildID),
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: verifyID, Kind: "finish_to_finish"}},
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
	privateRule := []planningbiz.RecordPlanDateRule{{
		SourceRowID: "record:" + hidden.ID, SourceDate: "finish",
		TargetRowID: "node:" + hiddenRoot.ID + ":ship", TargetDate: "start",
	}}
	saved, err := update(admin, hiddenRoot.ID, &privateRule)
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, hidden.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, hidden.ID), true)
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
	taskRules := []planningbiz.RecordPlanDateRule{{
		SourceRowID: "record:" + first.ID, SourceDate: "finish",
		TargetRowID: "record:" + second.ID, TargetDate: "start", OffsetWorkdays: 1,
	}}
	_, err = update(admin, taskOnly.ID, &taskRules)
	must(t, err)
	unbound := getPlan(admin, taskOnly.ID)
	if !unbound.DateRulesOverridden || !slices.Equal(unbound.DateRules, taskRules) {
		t.Fatalf("task-only plan lost its persisted rules: %+v", unbound)
	}
	preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, taskOnly.ID, planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-12-04", Direction: "forward",
	})
	must(t, err)
	index := slices.IndexFunc(preview.Items, func(item planning.RecordPlanScheduleItem) bool { return item.RowID == "record:"+second.ID })
	if index < 0 || preview.Items[index].Schedule.StartDate != "2026-12-08" {
		t.Fatalf("task-only rule did not affect preview: %+v", preview)
	}
}
