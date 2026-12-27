package planning_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectPlanScheduleUndoOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "联合排期撤回")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "undo-task", Key: "undo-task", Name: "排期任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return project
	}
	source, target := createProject("撤回上游"), createProject("撤回下游")
	estimate := 75
	original := &planningbiz.Schedule{DueDate: "2026-12-04", EstimateMinutes: &estimate}
	upstream, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), source.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "undo-task", Title: "已有单边日期", Schedule: (*workitemmodel.Schedule)(original),
	}, "")
	must(t, err)
	downstream, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "节点交付"}, "")
	must(t, err)
	predecessor := planning.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID}
	linked := true
	edge := planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: "node:" + downstream.ID + ":build", Revision: planActivityRevisionFixture(t, repo, admin, target.ID, downstream.ID, "node:"+downstream.ID+":build"),
		Predecessor: predecessor, Kind: "finish_to_start", ScheduleLinked: &linked,
	}
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), target.ID, downstream.ID, edge)
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), target.ID, downstream.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, target.ID, downstream.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, target.ID, downstream.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{
			NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: planningbiz.Schedule{EstimateMinutes: &estimate}}},
			Milestones:    []planning.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	operator := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, operator.MemberID))
	for _, project := range []definitionmodel.Project{source, target} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, operator.MemberID, "admin")
		must(t, err)
	}
	nonAnchor := max(source.ID, target.ID)
	setPeerRole := func(role string) {
		t.Helper()
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), nonAnchor, operator.MemberID, role)
		must(t, err)
	}
	undoActor := operator
	undoActor.RequestID = "cross-plan-undo"
	input := planningbiz.CrossProjectPlanScheduleInput{
		Plans:      []planning.CrossProjectPlanReference{{ProjectID: source.ID, RecordID: upstream.ID}, {ProjectID: target.ID, RecordID: downstream.ID}},
		AnchorDate: "2026-12-07", Direction: "forward",
		Durations: []planning.CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: predecessor, Workdays: 2}},
	}
	apply := func() planningbiz.CrossProjectPlanScheduleApplyResult {
		t.Helper()
		preview, err := repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(operator), input)
		must(t, err)
		result, err := repo.PlanSchedule.ApplyCrossProjectPlanSchedule(ctx, planningActor(operator), planningbiz.ApplyCrossProjectPlanScheduleInput{
			CrossProjectPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
		})
		must(t, err)
		return result
	}
	type scheduleState struct {
		upstream workitemmodel.Record
		target   planningbiz.RecordPlan
	}
	readState := func() scheduleState {
		t.Helper()
		current, err := repo.WorkItems.Record(ctx, workItemActor(admin), source.ID, upstream.ID)
		must(t, err)
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), target.ID, downstream.ID)
		must(t, err)
		return scheduleState{upstream: current, target: plan}
	}
	undo := func(actor testworld.Actor, id string) (planningbiz.CrossProjectPlanScheduleApplyResult, error) {
		return repo.Planning.UndoCrossProjectPlanSchedule(ctx, planningActor(actor), id)
	}
	before := readState()
	preview, err := repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(operator), input)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE cross_project_plan_schedule_applications
		ADD CONSTRAINT reject_cross_plan_apply_receipt CHECK (false) NOT VALID`)
	must(t, err)
	_, err = repo.PlanSchedule.ApplyCrossProjectPlanSchedule(ctx, planningActor(operator), planningbiz.ApplyCrossProjectPlanScheduleInput{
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
	foreign := foreignCalendarAdmin(t, repo)
	_, err = undo(foreign, applied.ApplicationID)
	requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_schedule_application_not_found")

	anchor := min(source.ID, target.ID)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), anchor, operator.MemberID, "editor")
	must(t, err)
	const unknownReceipt = "00000000-0000-7000-8000-000000000012"
	for _, id := range []string{applied.ApplicationID, unknownReceipt} {
		_, err = undo(undoActor, id)
		requireDomainError(t, err, http.StatusNotFound, "cross_project_plan_schedule_application_not_found")
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), anchor, operator.MemberID, "admin")
	must(t, err)

	_, err = db.ExecContext(ctx, `DELETE FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`, admin.TenantID, operator.MemberID)
	must(t, err)
	for _, id := range []string{applied.ApplicationID, unknownReceipt} {
		_, err = undo(undoActor, id)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, operator.MemberID))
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
		result planningbiz.CrossProjectPlanScheduleApplyResult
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
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}},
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
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), source.ID, upstream.ID, workitemtx.UpdateRecordTxInput{
		Revision: current.Revision, Schedule: &workitemmodel.Schedule{StartDate: current.Schedule.StartDate, DueDate: current.Schedule.DueDate, EstimateMinutes: &changedEstimate},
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
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), target.ID, downstream.ID, edge)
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
