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
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanNodeContainmentOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "节点日期覆盖验收")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "只读参考工序", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限工序", IsTask: true, Visibility: "participants"},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "节点覆盖计划", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{Title: "交付排期", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}, "developer": {admin.MemberID}}}, "")
	must(t, err)
	createTask := func(kind, title, nodeID, start, due string) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind,
			Title: title, OwnerID: root.ID, OwnerNodeID: nodeID, Schedule: &workitemmodel.Schedule{StartDate: start, DueDate: due}}, "")
		must(t, err)
		return task
	}
	first := createTask("locked-task", "前段固定任务", "intake", "2026-12-07", "2026-12-09")
	second := createTask("locked-task", "后段固定任务", "intake", "2026-12-09", "2026-12-11")
	createTask("locked-task", "仅归属父项的任务", "", "2026-12-01", "2026-12-23")
	createTask("locked-task", "另一节点任务", "build", "2026-12-02", "2026-12-18")
	estimate := 0
	beforeSchedule := planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-10", EstimateMinutes: &estimate}
	settings, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: beforeSchedule}},
			Milestones: []planning.RecordPlanMilestone{{ID: "handover", Title: "上线", Date: "2026-12-16"}}},
	})
	must(t, err)
	readPlan := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	input := planningbiz.RecordPlanScheduleInput{ContainNodeID: "intake"}
	preview := func() (planningbiz.RecordPlanSchedulePreview, error) {
		return repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, input)
	}
	apply := func(p planningbiz.RecordPlanSchedulePreview) (planningbiz.RecordPlanScheduleApplyResult, error) {
		return repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{RecordPlanScheduleInput: input, PreviewHash: p.PreviewHash})
	}
	undo := func(receipt string) (planningbiz.RecordPlanScheduleApplyResult, error) {
		return repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, receipt)
	}
	before := readPlan()
	for _, row := range before.Rows {
		if row.CanCoverTaskDates {
			t.Fatalf("editor plan advertised complete scheduling: %+v", row)
		}
	}
	adminPlan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
	must(t, err)
	for _, row := range adminPlan.Rows {
		if row.NodeID == "intake" && !row.CanCoverTaskDates {
			t.Fatalf("authorized plan omitted containment capability: %+v", row)
		}
	}
	proposed, err := preview()
	must(t, err)
	rowID := "node:" + root.ID + ":intake"
	if len(proposed.Items) != 1 || !proposed.Items[0].Changed || proposed.Items[0].RowID != rowID ||
		!reflect.DeepEqual(proposed.Items[0].Current, &beforeSchedule) || proposed.Items[0].Schedule.StartDate != "2026-12-07" ||
		proposed.Items[0].Schedule.DueDate != "2026-12-11" || proposed.Items[0].Schedule.EstimateMinutes == nil ||
		*proposed.Items[0].Schedule.EstimateMinutes != 0 || !reflect.DeepEqual(readPlan(), before) {
		t.Fatalf("wrong or mutating containment preview: %+v", proposed)
	}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planningbiz.RecordPlanScheduleInput{ContainNodeID: "build"})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	applied, err := apply(proposed)
	must(t, err)
	if applied.ChangedCount != 1 || applied.PlanRevision != settings.Revision+1 || applied.ApplicationID == "" {
		t.Fatalf("coverage should change exactly one node and return undo: %+v", applied)
	}
	after := readPlan()
	if !reflect.DeepEqual(after.Settings.NodeSchedules[0].Schedule, proposed.Items[0].Schedule) ||
		!reflect.DeepEqual(after.Settings.Milestones, before.Settings.Milestones) {
		t.Fatalf("apply changed unrelated plan settings: %+v", after.Settings)
	}
	for _, child := range []workitemmodel.Record{first, second} {
		current, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, child.ID)
		must(t, err)
		if current.Revision != child.Revision || !reflect.DeepEqual(current.Schedule, child.Schedule) {
			t.Fatalf("coverage touched a fixed child: %+v", current)
		}
	}
	covered, err := preview()
	must(t, err)
	unchanged, err := apply(covered)
	must(t, err)
	if unchanged.ChangedCount != 0 || unchanged.ApplicationID != "" || unchanged.PlanRevision != applied.PlanRevision {
		t.Fatalf("covered plan wrote again: %+v", unchanged)
	}
	restored, err := undo(applied.ApplicationID)
	must(t, err)
	replay, err := undo(applied.ApplicationID)
	must(t, err)
	if restored.ChangedCount != 1 || restored != replay || !reflect.DeepEqual(readPlan().Settings.NodeSchedules, before.Settings.NodeSchedules) {
		t.Fatalf("withdrawal did not restore the exact previous schedule: %+v %+v", restored, replay)
	}

	stale, err := preview()
	must(t, err)
	partial := createTask("locked-task", "只填开始日的固定任务", "intake", "2026-12-04", "")
	_, err = apply(stale)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	fresh, err := preview()
	must(t, err)
	if len(fresh.Items) != 1 || fresh.Items[0].Schedule.StartDate != "2026-12-04" || fresh.Items[0].Schedule.DueDate != "2026-12-11" {
		t.Fatalf("partial child boundary was not preserved: %+v", fresh)
	}
	applied, err = apply(fresh)
	must(t, err)
	binding, err := repo.Planning.GetRecordTaskNodeBinding(ctx, planningActor(admin), project.ID, root.ID, partial.ID)
	must(t, err)
	_, err = repo.Planning.SetRecordTaskNode(ctx, planningActor(admin), project.ID, root.ID, partial.ID, planningbiz.SetRecordTaskNodeInput{
		BindingRevision: binding.BindingRevision,
	})
	must(t, err)
	_, err = undo(applied.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
	if !reflect.DeepEqual(readPlan().Settings.NodeSchedules[0].Schedule, fresh.Items[0].Schedule) {
		t.Fatal("stale withdrawal wrote to the node")
	}

	latest, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: latest.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(latest),
		RecordPlanSettings: planningbiz.RecordPlanSettings{Revision: latest.Settings.Revision,
			NodeSchedules: before.Settings.NodeSchedules, Milestones: before.Settings.Milestones},
	})
	must(t, err)
	fixed := createTask("locked-task", "已有固定前置日期", "", "2026-12-07", "2026-12-07")
	latest, err = repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
	must(t, err)
	rules := []planningbiz.RecordPlanDateRule{{SourceRowID: "record:" + fixed.ID, SourceDate: "finish", TargetRowID: rowID, TargetDate: "start"}}
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{
		RecordRevision: latest.WorkItemRevision, Revision: planSettingsRevisionValueFixture(latest), Rules: &rules,
	})
	must(t, err)
	_, err = preview()
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_fixed_conflict")
	if !reflect.DeepEqual(readPlan().Settings.NodeSchedules[0].Schedule, beforeSchedule) {
		t.Fatal("conflicting coverage changed current dates")
	}
	createTask("private-task", "调用者不可见的边界", "intake", "2026-12-01", "2026-12-30")
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planningbiz.RecordPlanScheduleInput{ContainNodeID: "intake"})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
