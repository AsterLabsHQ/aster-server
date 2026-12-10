package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/store"
)

func TestRecordScheduleFormTargetAndExactDraftOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "表单排期配置")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		store.ProjectWorkItemType{ID: "private-parent", Key: "private-parent", Name: "受限父项", Visibility: "participants"},
		store.ProjectWorkItemType{ID: "locked-parent", Key: "locked-parent", Name: "只读父项",
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "表单联动", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(kind, owner, title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, OwnerID: owner, Title: title,
		}, "")
		must(t, err)
		return record
	}
	form := func(actor store.Principal, record store.Record) store.RecordForm {
		t.Helper()
		result, err := readWorkItemRecordDetailForm(repo, ctx, actor, project.ID, record.ID)
		must(t, err)
		return result
	}
	root := create("delivery", "", "父计划")
	parent := create("public-task", root.ID, "中间任务")
	child := create("public-task", parent.ID, "可编辑任务")
	standalone := create("public-task", "", "独立任务")
	hidden := create("private-parent", "", "隐蔽父项")
	hiddenChild := create("public-task", hidden.ID, "可读任务")
	locked := create("locked-parent", "", "无父项编辑权限")
	lockedChild := create("public-task", locked.ID, "归属只读父项")
	for _, test := range []struct {
		actor  store.Principal
		record store.Record
		want   string
	}{
		{editor, child, root.ID}, {editor, standalone, standalone.ID}, {editor, root, ""},
		{editor, hiddenChild, ""}, {editor, lockedChild, ""}, {viewer, child, ""},
	} {
		if got := form(test.actor, test.record).SchedulePlanRootID; got != test.want {
			t.Fatalf("%s task %q plan root = %q, want %q", test.actor.MemberID, test.record.Title, got, test.want)
		}
	}

	stale := form(editor, child)
	staleRecord, err := readWorkItemRecord(repo, ctx, editor, project.ID, child.ID)
	must(t, err)
	if stale.RecordRevision != staleRecord.WorkItemRevision {
		t.Fatal("task detail did not issue the same scoped revision as the work item")
	}
	editedTitle := "同步修改任务"
	changed, err := updateWorkItemRecord(repo, ctx, editor, project.ID, child.ID, store.UpdateWorkItemInput{
		Revision: stale.RecordRevision, UpdateRecordInput: store.UpdateRecordInput{Title: &editedTitle},
	})
	must(t, err)
	estimate := 0
	input := store.RecordPlanScheduleInput{Direction: "forward", Change: &store.RecordPlanScheduleChange{
		RowID: "record:" + child.ID, ExpectedRecordRevision: &staleRecord.Revision,
		Schedule: &planningkit.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-08", EstimateMinutes: &estimate},
	}}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")
	input.Change.ExpectedRecordRevision = &changed.Revision
	preview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, input)
	must(t, err)
	if len(preview.Items) != 1 || preview.Items[0].Workdays != 3 {
		t.Fatalf("unexpected exact task preview: %+v", preview)
	}
	applied, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, admin, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	saved, err := readWorkItemRecord(repo, ctx, editor, project.ID, child.ID)
	must(t, err)
	if applied.ChangedCount != 1 || applied.ApplicationID == "" || saved.Title != editedTitle || saved.Schedule == nil ||
		saved.Schedule.StartDate != "2026-12-04" || saved.Schedule.DueDate != "2026-12-08" ||
		saved.Schedule.EstimateMinutes == nil || *saved.Schedule.EstimateMinutes != 0 {
		t.Fatalf("exact task apply lost draft values: %+v %+v", applied, saved)
	}

	changedPlan, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: store.RecordPlanSettings{
			Milestones: []store.RecordPlanMilestone{{ID: "release", Title: "发布", Date: "2026-12-11"}},
		},
	})
	must(t, err)
	stalePlanRevision := changedPlan.Revision - 1
	input.Change.RowID = "node:" + root.ID + ":intake"
	input.Change.ExpectedRecordRevision = &root.Revision
	input.Change.ExpectedPlanRevision = &stalePlanRevision
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")
}
