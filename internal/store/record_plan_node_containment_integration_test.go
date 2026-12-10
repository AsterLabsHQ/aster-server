package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanNodeContainmentOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "节点日期覆盖验收")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "只读参考工序", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限工序", IsTask: true, Visibility: "participants"},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "节点覆盖计划", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "交付排期", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}, "developer": {admin.MemberID}}}, "")
	must(t, err)
	createTask := func(kind, title, nodeID, start, due string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind,
			Title: title, OwnerID: root.ID, OwnerNodeID: nodeID, Schedule: &store.Schedule{StartDate: start, DueDate: due}}, "")
		must(t, err)
		return task
	}
	first := createTask("locked-task", "前段固定任务", "intake", "2026-12-07", "2026-12-09")
	second := createTask("locked-task", "后段固定任务", "intake", "2026-12-09", "2026-12-11")
	createTask("locked-task", "仅归属父项的任务", "", "2026-12-01", "2026-12-23")
	createTask("locked-task", "另一节点任务", "build", "2026-12-02", "2026-12-18")
	estimate := 0
	beforeSchedule := store.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-10", EstimateMinutes: &estimate}
	settings, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: beforeSchedule}},
			Milestones: []store.RecordPlanMilestone{{ID: "handover", Title: "上线", Date: "2026-12-16"}}},
	})
	must(t, err)
	readPlan := func() store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, editor, project.ID, root.ID)
		must(t, err)
		return plan
	}
	input := store.RecordPlanScheduleInput{ContainNodeID: "intake"}
	preview := func() (store.RecordPlanSchedulePreview, error) {
		return store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, input)
	}
	apply := func(p store.RecordPlanSchedulePreview) (store.RecordPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, admin, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{RecordPlanScheduleInput: input, PreviewHash: p.PreviewHash})
	}
	undo := func(receipt string) (store.RecordPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, admin, project.ID, root.ID, receipt)
	}
	before := readPlan()
	for _, row := range before.Rows {
		if row.CanCoverTaskDates {
			t.Fatalf("editor plan advertised complete scheduling: %+v", row)
		}
	}
	adminPlan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, root.ID)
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
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, store.RecordPlanScheduleInput{ContainNodeID: "build"})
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
	for _, child := range []store.Record{first, second} {
		current, err := readWorkItemRecord(repo, ctx, editor, project.ID, child.ID)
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
	binding, err := store.PlanningForTest(repo).GetRecordTaskNodeBinding(ctx, admin, project.ID, root.ID, partial.ID)
	must(t, err)
	_, err = store.PlanningForTest(repo).SetRecordTaskNode(ctx, admin, project.ID, root.ID, partial.ID, store.SetRecordTaskNodeInput{
		BindingRevision: binding.BindingRevision,
	})
	must(t, err)
	_, err = undo(applied.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
	if !reflect.DeepEqual(readPlan().Settings.NodeSchedules[0].Schedule, fresh.Items[0].Schedule) {
		t.Fatal("stale withdrawal wrote to the node")
	}

	latest, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, root.ID)
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision: latest.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(latest),
		RecordPlanSettings: store.RecordPlanSettings{Revision: latest.Settings.Revision,
			NodeSchedules: before.Settings.NodeSchedules, Milestones: before.Settings.Milestones},
	})
	must(t, err)
	fixed := createTask("locked-task", "已有固定前置日期", "", "2026-12-07", "2026-12-07")
	latest, err = store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, root.ID)
	must(t, err)
	rules := []store.RecordPlanDateRule{{SourceRowID: "record:" + fixed.ID, SourceDate: "finish", TargetRowID: rowID, TargetDate: "start"}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{
		RecordRevision: latest.WorkItemRevision, Revision: planSettingsRevisionValueFixture(latest), Rules: &rules,
	})
	must(t, err)
	_, err = preview()
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_fixed_conflict")
	if !reflect.DeepEqual(readPlan().Settings.NodeSchedules[0].Schedule, beforeSchedule) {
		t.Fatal("conflicting coverage changed current dates")
	}
	createTask("private-task", "调用者不可见的边界", "intake", "2026-12-01", "2026-12-30")
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, store.RecordPlanScheduleInput{ContainNodeID: "intake"})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
