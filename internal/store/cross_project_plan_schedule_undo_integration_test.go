package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestCrossProjectPlanScheduleUndoOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "联合排期撤回")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "undo-task", Key: "undo-task", Name: "排期任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	source, target := createProject("撤回上游"), createProject("撤回下游")
	estimate := 75
	original := &store.Schedule{DueDate: "2026-12-04", EstimateMinutes: &estimate}
	upstream, err := createRecordForTest(repo, ctx, admin, source.ID, store.CreateRecordInput{
		TypeID: "undo-task", Title: "已有单边日期", Schedule: original,
	}, "")
	must(t, err)
	downstream, err := createRecordForTest(repo, ctx, admin, target.ID, store.CreateRecordInput{TypeID: "delivery", Title: "节点交付"}, "")
	must(t, err)
	predecessor := store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID}
	linked := true
	edge := store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + downstream.ID + ":build", Revision: planActivityRevisionFixture(t, repo, admin, target.ID, downstream.ID, "node:"+downstream.ID+":build"),
		Predecessor: predecessor, Kind: "finish_to_start", ScheduleLinked: &linked,
	}
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ID, downstream.ID, edge)
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, target.ID, downstream.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, target.ID, downstream.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, target.ID, downstream.ID),
		RecordPlanSettings: store.RecordPlanSettings{
			NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: store.Schedule{EstimateMinutes: &estimate}}},
			Milestones:    []store.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	operator := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, operator.MemberID))
	for _, project := range []store.Project{source, target} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, operator.MemberID, "admin")
		must(t, err)
	}
	nonAnchor := max(source.ID, target.ID)
	setPeerRole := func(role string) {
		t.Helper()
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), nonAnchor, operator.MemberID, role)
		must(t, err)
	}
	undoActor := operator
	undoActor.RequestID = "cross-plan-undo"
	input := store.CrossProjectPlanScheduleInput{
		Plans:      []store.CrossProjectPlanReference{{ProjectID: source.ID, RecordID: upstream.ID}, {ProjectID: target.ID, RecordID: downstream.ID}},
		AnchorDate: "2026-12-07", Direction: "forward",
		Durations: []store.CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: predecessor, Workdays: 2}},
	}
	apply := func() store.CrossProjectPlanScheduleApplyResult {
		t.Helper()
		preview, err := store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, operator, input)
		must(t, err)
		result, err := store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, operator, store.ApplyCrossProjectPlanScheduleInput{
			CrossProjectPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
		})
		must(t, err)
		return result
	}
	type scheduleState struct {
		upstream store.Record
		target   store.RecordPlan
	}
	readState := func() scheduleState {
		t.Helper()
		current, err := readWorkItemRecord(repo, ctx, admin, source.ID, upstream.ID)
		must(t, err)
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, target.ID, downstream.ID)
		must(t, err)
		return scheduleState{upstream: current, target: plan}
	}
	undo := func(actor store.Principal, id string) (store.CrossProjectPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).UndoCrossProjectPlanSchedule(ctx, actor, id)
	}
	before := readState()
	preview, err := store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, operator, input)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE cross_project_plan_schedule_applications
		ADD CONSTRAINT reject_cross_plan_apply_receipt CHECK (false) NOT VALID`)
	must(t, err)
	_, err = store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, operator, store.ApplyCrossProjectPlanScheduleInput{
		CrossProjectPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
	})
	if err == nil {
		t.Fatal("expected insertion of the apply receipt to fail")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE cross_project_plan_schedule_applications DROP CONSTRAINT reject_cross_plan_apply_receipt`)
	must(t, err)
	if !reflect.DeepEqual(readState(), before) {
		t.Fatal("failed receipt insertion left dates in either project")
	}
	applied := apply()
	if applied.ApplicationID == "" || applied.ChangedCount < 2 {
		t.Fatalf("changed batch did not issue a receipt: %+v", applied)
	}
	if noOp := apply(); noOp.ChangedCount != 0 || noOp.ApplicationID != "" {
		t.Fatalf("no-op issued a receipt: %+v", noOp)
	}
	_, err = undo(admin, applied.ApplicationID)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_schedule_application_not_found")
	foreign := otherTenantAdmin(t, db)
	_, err = undo(foreign, applied.ApplicationID)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_schedule_application_not_found")

	anchor := min(source.ID, target.ID)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), anchor, operator.MemberID, "editor")
	must(t, err)
	const unknownReceipt = "00000000-0000-7000-8000-000000000012"
	for _, id := range []string{applied.ApplicationID, unknownReceipt} {
		_, err = undo(undoActor, id)
		requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_schedule_application_not_found")
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), anchor, operator.MemberID, "admin")
	must(t, err)

	_, err = db.ExecContext(ctx, `DELETE FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`, admin.TenantID, operator.MemberID)
	must(t, err)
	for _, id := range []string{applied.ApplicationID, unknownReceipt} {
		_, err = undo(undoActor, id)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, operator.MemberID))
	setPeerRole("editor")
	_, err = undo(undoActor, applied.ApplicationID)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	setPeerRole("admin")

	beforeUndo := readState()
	_, err = db.ExecContext(ctx, `ALTER TABLE cross_project_plan_schedule_applications
		ADD CONSTRAINT reject_cross_plan_undo_receipt CHECK (undo_result IS NULL) NOT VALID`)
	must(t, err)
	if _, err := undo(undoActor, applied.ApplicationID); err == nil {
		t.Fatal("expected completion of the undo receipt to fail")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE cross_project_plan_schedule_applications DROP CONSTRAINT reject_cross_plan_undo_receipt`)
	must(t, err)
	if !reflect.DeepEqual(readState(), beforeUndo) {
		t.Fatal("failed receipt write left changes in either project")
	}

	type undoOutcome struct {
		result store.CrossProjectPlanScheduleApplyResult
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan undoOutcome, 2)
	for range 2 {
		go func() {
			<-start
			result, err := undo(undoActor, applied.ApplicationID)
			outcomes <- undoOutcome{result: result, err: err}
		}()
	}
	close(start)
	first, second := <-outcomes, <-outcomes
	must(t, first.err)
	must(t, second.err)
	if first.result.ChangedCount != applied.ChangedCount || first.result.ApplicationID != "" || !reflect.DeepEqual(first.result, second.result) {
		t.Fatalf("expected one stable result from concurrent retries: %+v, %+v", first.result, second.result)
	}
	restored := readState()
	if !reflect.DeepEqual(restored.upstream.Schedule, before.upstream.Schedule) || restored.upstream.Revision != before.upstream.Revision+2 {
		t.Fatalf("undo did not restore the original partial task dates and estimate: %+v", restored.upstream)
	}
	if !reflect.DeepEqual(restored.target.Settings.NodeSchedules, before.target.Settings.NodeSchedules) ||
		!reflect.DeepEqual(restored.target.Settings.Milestones, before.target.Settings.Milestones) {
		t.Fatal("undo did not restore partial and absent node dates while preserving milestones")
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events a
		JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE a.tenant_id=$1 AND a.project_id IN ($2,$3) AND a.request_id=$4
		AND a.event_type IN ('work_item.schedule_changed','work_item.plan_updated')`, admin.TenantID, source.ID, target.ID, undoActor.RequestID).Scan(&events))
	if events != 2 {
		t.Fatalf("expected exactly one committed schedule event per project, got %d", events)
	}
	setPeerRole("editor")
	_, err = undo(undoActor, applied.ApplicationID)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	setPeerRole("admin")

	calendarReceipt := apply()
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}},
	})
	must(t, err)
	calendarState := readState()
	_, err = undo(undoActor, calendarReceipt.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_application")
	if !reflect.DeepEqual(readState(), calendarState) {
		t.Fatal("calendar conflict changed dates")
	}

	input.AnchorDate = "2026-12-10"
	editedReceipt := apply()
	current := readState().upstream
	changedEstimate := 90
	_, err = updateRecordForTest(repo, ctx, admin, source.ID, upstream.ID, store.UpdateRecordInput{
		Revision: current.Revision, Schedule: &store.Schedule{StartDate: current.Schedule.StartDate, DueDate: current.Schedule.DueDate, EstimateMinutes: &changedEstimate},
	})
	must(t, err)
	editedState := readState()
	_, err = undo(undoActor, editedReceipt.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_application")
	if !reflect.DeepEqual(readState(), editedState) {
		t.Fatal("stale batch overwrote the newer task schedule or changed the other project")
	}

	input.AnchorDate = "2026-12-14"
	relinkedReceipt := apply()
	linked = false
	edge.Revision = planActivityRevisionFixture(t, repo, admin, target.ID, downstream.ID, edge.TargetID)
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ID, downstream.ID, edge)
	must(t, err)
	newScope := readState()
	_, err = undo(undoActor, relinkedReceipt.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_application")
	if !reflect.DeepEqual(readState(), newScope) {
		t.Fatal("changed dependency graph did not guard both projects")
	}
	replay, err := undo(undoActor, applied.ApplicationID)
	must(t, err)
	if !reflect.DeepEqual(replay, first.result) || !reflect.DeepEqual(readState(), newScope) {
		t.Fatal("replay after a later calendar and dependency change must only return the recorded result")
	}
}
