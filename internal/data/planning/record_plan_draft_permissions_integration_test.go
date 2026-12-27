package planning_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanDraftPublishPermissionGuardsLivePathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "草稿权限")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "staged-task", Key: "staged-task", Name: "分阶段任务", IsTask: true,
			RoleIDs: []string{"developer"}, WorkflowIDs: []string{"staged-flow"}, DefaultWorkflowID: "staged-flow"})
	config.Workflows = append(config.Workflows, configmodel.ProjectWorkflow{ID: "staged-flow", Key: "staged-flow", Name: "分阶段流程",
		InitialStatusID: "draft", Statuses: slices.Clone(config.Workflows[0].Statuses), NodeFlow: &configmodel.ProjectNodeFlow{
			StartNodeID: "work", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "work", Name: "实施", Completion: "any", RoleIDs: []string{"developer"}}},
		}})
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "排期发布权限", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, actor := range []testworld.Actor{editor, publisher} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {editor.MemberID}}}, "")
	must(t, err)
	makeTask := func(owner, title string) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", OwnerID: owner, Title: title}, "")
		must(t, err)
		return task
	}
	parent := makeTask(root.ID, "工序")
	child := makeTask(parent.ID, "嵌套任务")
	getPlan := func(actor testworld.Actor) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	editOnly := getPlan(editor)
	if !editOnly.CanEdit || editOnly.CanPublishDirect == nil || *editOnly.CanPublishDirect {
		t.Fatalf("unexpected edit-only plan access: %+v", editOnly)
	}
	if canPublish := getPlan(publisher).CanPublishDirect; canPublish == nil || !*canPublish {
		t.Fatalf("publisher affordance missing: %v", canPublish)
	}
	day := "2026-12-07"
	schedule := planningbiz.Schedule{StartDate: day, DueDate: day}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(editor), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: editOnly.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(editOnly),
		RecordPlanSettings: planningbiz.RecordPlanSettings{Revision: editOnly.Settings.Revision, NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: schedule}}}})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(editor), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{RecordRevision: editOnly.WorkItemRevision,
		Revision: planSettingsRevisionValueFixture(editOnly), Rules: &[]planningbiz.RecordPlanDateRule{}})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, child.ID, workitemtx.UpdateRecordTxInput{Revision: child.Revision, Schedule: (*workitemmodel.Schedule)(&schedule)})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	batchConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for _, trial := range []struct {
		actor   testworld.Actor
		allowed bool
	}{{editor, false}, {publisher, true}} {
		preview, err := repo.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActor(trial.actor), project.ID, workitemmodel.RecordBatchUpdateInput{
			ExpectedConfigRevision: batchConfig.Revision,
			Items: []workitemmodel.RecordBatchUpdateItem{{
				ID: child.ID, Revision: lifecycleFixtureRevision(t, repo, trial.actor, project.ID, child.ID), Schedule: (*workitemmodel.Schedule)(&schedule),
			}},
		})
		must(t, err)
		if preview.CanApply != trial.allowed || len(preview.Items) != 1 || !trial.allowed && preview.Items[0].Code != "record_plan_draft_publish_forbidden" {
			t.Fatalf("parent publication permission for %s: %+v", trial.actor.MemberID, preview)
		}
	}
	workdays := 3
	duration := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{RowID: "record:" + child.ID,
		PlannedDuration: &planningbiz.RecordPlanPlannedDuration{Workdays: &workdays}}}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, parent.ID, duration)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(editor), project.ID, parent.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: duration, PreviewHash: strings.Repeat("0", 64)})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	// A task with its own workflow nodes still belongs to the plan above it.
	staged, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "staged-task", OwnerID: root.ID, Title: "分阶段任务",
		RoleAssignments: map[string][]string{"developer": {editor.MemberID}}}, "")
	must(t, err)
	nodeRow := "node:" + staged.ID + ":work"
	for _, reader := range []testworld.Actor{editor, publisher} {
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(reader), project.ID, staged.ID)
		must(t, err)
		movable := slices.ContainsFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == nodeRow && row.ScheduleRevision != "" })
		if movable != (reader == publisher) {
			t.Fatalf("%s may move the node of the task: %t", reader.MemberID, movable)
		}
	}
	stagedDuration := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{RowID: nodeRow,
		PlannedDuration: &planningbiz.RecordPlanPlannedDuration{Workdays: &workdays}}}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, staged.ID, stagedDuration)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(editor), project.ID, staged.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: stagedDuration, PreviewHash: strings.Repeat("0", 64)})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	before := makeTask(staged.ID, "实施准备")
	link := planningbiz.UpdateRecordPlanActivityDependenciesInput{Revision: planActivityRevisionFixture(t, repo, editor, project.ID, staged.ID, nodeRow), TargetID: nodeRow,
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: "record:" + before.ID, Kind: "finish_to_finish"}}}
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(editor), project.ID, staged.ID, link)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	link.Revision = planActivityRevisionFixture(t, repo, publisher, project.ID, staged.ID, nodeRow)
	linked, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(publisher), project.ID, staged.ID, link)
	must(t, err)
	link.Revision, link.Remove, link.Set = linked.ActivityRevision, []string{"record:" + before.ID}, nil
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(publisher), project.ID, staged.ID, link)
	must(t, err)
	title := "普通详情改名"
	child, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, child.ID, workitemtx.UpdateRecordTxInput{Revision: child.Revision, Title: &title})
	must(t, err)
	pred := makeTask(parent.ID, "同层前置任务")
	dependency := planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: planActivityRevisionFixture(t, repo, editor, project.ID, parent.ID, "record:"+child.ID),
		Set: []planningbiz.TaskDependency{{PredecessorID: pred.ID, Kind: "finish_to_start"}}}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(editor), project.ID, parent.ID, child.ID, dependency)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	emptyDepDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(editor), project.ID, parent.ID)
	must(t, err)
	depDraft, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, parent.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: emptyDepDraft.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{RowID: "record:" + child.ID, Dependencies: &[]planningbiz.PlanActivityDependency{{
			PredecessorID: "record:" + pred.ID, Kind: "finish_to_start",
		}}}},
	})
	must(t, err)
	editorReview := planningbiz.PreviewRecordPlanDraftInput{Revision: depDraft.Revision}
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(editor), project.ID, parent.ID, editorReview)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	adminDepDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(admin), project.ID, parent.ID)
	must(t, err)
	depReview := planningbiz.PreviewRecordPlanDraftInput{Revision: adminDepDraft.Revision}
	depPreview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, parent.ID, depReview)
	must(t, err)
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(editor), project.ID, parent.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: editorReview, PreviewHash: depPreview.PreviewHash,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	publisherDepDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(publisher), project.ID, parent.ID)
	must(t, err)
	_, err = repo.Planning.ResetRecordPlanDraft(ctx, planningActor(publisher), project.ID, parent.ID, planningbiz.ResetRecordPlanDraftInput{Revision: publisherDepDraft.Revision})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	depResult, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, parent.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: depReview, PreviewHash: depPreview.PreviewHash,
	})
	must(t, err)
	if depResult.ChangedCount != 1 {
		t.Fatalf("administrator did not publish nested dependency: %+v", depResult)
	}
	child, err = repo.WorkItems.Record(ctx, workItemActor(publisher), project.ID, child.ID)
	must(t, err)
	removed, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(publisher), project.ID, parent.ID, child.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, publisher, project.ID, parent.ID, "record:"+child.ID), Remove: []string{pred.ID},
	})
	must(t, err)
	if removed.Revision != child.Revision+1 {
		t.Fatalf("publisher could not remove nested dependency through live path: %+v", removed)
	}

	origin := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: day}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(publisher), project.ID, root.ID, origin)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, publisher.MemberID))
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, publisher.MemberID, "admin")
	must(t, err)
	preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(publisher), project.ID, root.ID, origin)
	must(t, err)
	result, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(publisher), project.ID, root.ID,
		planningbiz.ApplyRecordPlanScheduleInput{RecordPlanScheduleInput: origin, PreviewHash: preview.PreviewHash})
	must(t, err)
	if result.ApplicationID == "" || result.ChangedCount == 0 {
		t.Fatalf("publisher failed to apply live plan: %+v", result)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, publisher.MemberID, "editor")
	must(t, err)
	_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(publisher), project.ID, root.ID, result.ApplicationID)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
