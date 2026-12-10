package store_test

import (
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanDraftPublishPermissionGuardsLivePathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "草稿权限")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "排期发布权限", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, publisher} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "交付",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {editor.MemberID}}}, "")
	must(t, err)
	makeTask := func(owner, title string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "task", OwnerID: owner, Title: title}, "")
		must(t, err)
		return task
	}
	parent := makeTask(root.ID, "工序")
	child := makeTask(parent.ID, "嵌套任务")
	getPlan := func(actor store.Principal) store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, root.ID)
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
	schedule := store.Schedule{StartDate: day, DueDate: day}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, editor, project.ID, root.ID, store.UpdateRecordPlanInput{RecordRevision: editOnly.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(editOnly),
		RecordPlanSettings: store.RecordPlanSettings{Revision: editOnly.Settings.Revision, NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: schedule}}}})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, editor, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{RecordRevision: editOnly.WorkItemRevision,
		Revision: planSettingsRevisionValueFixture(editOnly), Rules: &[]store.RecordPlanDateRule{}})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, child.ID, store.UpdateRecordInput{Revision: child.Revision, Schedule: &schedule})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	workdays := 3
	duration := store.RecordPlanScheduleInput{Direction: "forward", Change: &store.RecordPlanScheduleChange{RowID: "record:" + child.ID,
		PlannedDuration: &store.RecordPlanPlannedDuration{Workdays: &workdays}}}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, parent.ID, duration)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	_, err = store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, editor, project.ID, parent.ID, store.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: duration, PreviewHash: strings.Repeat("0", 64)})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	title := "普通详情改名"
	child, err = updateRecordForTest(repo, ctx, editor, project.ID, child.ID, store.UpdateRecordInput{Revision: child.Revision, Title: &title})
	must(t, err)
	pred := makeTask(parent.ID, "同层前置任务")
	dependency := store.UpdateRecordPlanTaskDependenciesInput{Revision: planActivityRevisionFixture(t, repo, editor, project.ID, parent.ID, "record:"+child.ID),
		Set: []store.TaskDependency{{PredecessorID: pred.ID, Kind: "finish_to_start"}}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, editor, project.ID, parent.ID, child.ID, dependency)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	emptyDepDraft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, editor, project.ID, parent.ID)
	must(t, err)
	depDraft, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, editor, project.ID, parent.ID, store.SaveRecordPlanDraftInput{
		Revision: emptyDepDraft.Revision, Changes: []store.RecordPlanDraftEdit{{RowID: "record:" + child.ID, Dependencies: &[]store.PlanActivityDependency{{
			PredecessorID: "record:" + pred.ID, Kind: "finish_to_start",
		}}}},
	})
	must(t, err)
	editorReview := store.PreviewRecordPlanDraftInput{Revision: depDraft.Revision}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, editor, project.ID, parent.ID, editorReview)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	adminDepDraft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, admin, project.ID, parent.ID)
	must(t, err)
	depReview := store.PreviewRecordPlanDraftInput{Revision: adminDepDraft.Revision}
	depPreview, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, project.ID, parent.ID, depReview)
	must(t, err)
	_, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, editor, project.ID, parent.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: editorReview, PreviewHash: depPreview.PreviewHash,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	publisherDepDraft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, publisher, project.ID, parent.ID)
	must(t, err)
	_, err = store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, publisher, project.ID, parent.ID, store.ResetRecordPlanDraftInput{Revision: publisherDepDraft.Revision})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	depResult, err := store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, admin, project.ID, parent.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: depReview, PreviewHash: depPreview.PreviewHash,
	})
	must(t, err)
	if depResult.ChangedCount != 1 {
		t.Fatalf("administrator did not publish nested dependency: %+v", depResult)
	}
	child, err = readWorkItemRecord(repo, ctx, publisher, project.ID, child.ID)
	must(t, err)
	removed, err := store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, publisher, project.ID, parent.ID, child.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, publisher, project.ID, parent.ID, "record:"+child.ID), Remove: []string{pred.ID},
	})
	must(t, err)
	if removed.Revision != child.Revision+1 {
		t.Fatalf("publisher could not remove nested dependency through live path: %+v", removed)
	}

	origin := store.RecordPlanScheduleInput{Direction: "forward", AnchorDate: day}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, publisher, project.ID, root.ID, origin)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, publisher.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, publisher.MemberID, "admin")
	must(t, err)
	preview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, publisher, project.ID, root.ID, origin)
	must(t, err)
	result, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, publisher, project.ID, root.ID,
		store.ApplyRecordPlanScheduleInput{RecordPlanScheduleInput: origin, PreviewHash: preview.PreviewHash})
	must(t, err)
	if result.ApplicationID == "" || result.ChangedCount == 0 {
		t.Fatalf("publisher failed to apply live plan: %+v", result)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, publisher.MemberID, "editor")
	must(t, err)
	_, err = store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, publisher, project.ID, root.ID, result.ApplicationID)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
