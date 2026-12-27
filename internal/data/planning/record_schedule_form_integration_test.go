package planning_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordScheduleFormTargetAndExactDraftOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "表单排期配置")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-parent", Key: "private-parent", Name: "受限父项", Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "locked-parent", Key: "locked-parent", Name: "只读父项",
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "表单联动", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(kind, owner, title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, OwnerID: owner, Title: title,
		}, "")
		must(t, err)
		return record
	}
	form := func(actor testworld.Actor, record workitemmodel.Record) workitemmodel.RecordForm {
		t.Helper()
		result, err := repo.WorkItems.RecordDetailForm(ctx, workItemActor(actor), project.ID, record.ID)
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
		actor  testworld.Actor
		record workitemmodel.Record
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
	staleRecord, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, child.ID)
	must(t, err)
	if stale.RecordRevision != staleRecord.WorkItemRevision {
		t.Fatal("task detail did not issue the same scoped revision as the work item")
	}
	oldProof := planScheduleProofFixture(t, repo, admin, project.ID, root.ID, "record:"+child.ID)
	editedTitle := "同步修改任务"
	_, err = repo.WorkItems.UpdateWorkItem(ctx, workItemActor(editor), project.ID, child.ID, workitemmodel.UpdateWorkItemInput{
		Revision: stale.RecordRevision, Title: &editedTitle,
	})
	must(t, err)
	estimate := 0
	input := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{
		RowID: "record:" + child.ID, ExpectedScheduleRevision: oldProof,
		Schedule: &planningmodel.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-08", EstimateMinutes: &estimate},
	}}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")
	input.Change.ExpectedScheduleRevision = planScheduleProofFixture(t, repo, admin, project.ID, root.ID, input.Change.RowID)
	preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, input)
	must(t, err)
	if len(preview.Items) != 1 || preview.Items[0].Workdays != 3 {
		t.Fatalf("unexpected exact task preview: %+v", preview)
	}
	applied, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	saved, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, child.ID)
	must(t, err)
	if applied.ChangedCount != 1 || applied.ApplicationID == "" || saved.Title != editedTitle || saved.Schedule == nil ||
		saved.Schedule.StartDate != "2026-12-04" || saved.Schedule.DueDate != "2026-12-08" ||
		saved.Schedule.EstimateMinutes == nil || *saved.Schedule.EstimateMinutes != 0 {
		t.Fatalf("exact task apply lost draft values: %+v %+v", applied, saved)
	}

	input.Change.RowID = "node:" + root.ID + ":intake"
	input.Change.ExpectedScheduleRevision = planScheduleProofFixture(t, repo, admin, project.ID, root.ID, input.Change.RowID)
	changedPlan, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{
			Milestones: []planning.RecordPlanMilestone{{ID: "release", Title: "发布", Date: "2026-12-11"}},
		},
	})
	must(t, err)
	if changedPlan.Revision < 1 || input.Change.ExpectedScheduleRevision == planScheduleProofFixture(t, repo, admin, project.ID, root.ID, input.Change.RowID) {
		t.Fatal("settings change did not invalidate node schedule revision")
	}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")
}
