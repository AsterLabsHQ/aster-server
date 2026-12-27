package planning_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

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

func TestRecordPlanScheduleUndoOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	scheduler := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "undo-plan-test"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "排期撤回")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "排期撤回", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, scheduler.MemberID))
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, scheduler.MemberID, "admin")
	must(t, err)

	create := func(typeID, ownerID, title string, schedule *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: typeID, OwnerID: ownerID, Title: title, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "", "交付计划", nil)
	estimate := 75
	partial := create("public-task", root.ID, "已有单边日期", &planningbiz.Schedule{DueDate: "2026-12-08", EstimateMinutes: &estimate})
	unscheduled := create("public-task", root.ID, "尚未排期", nil)
	boundary := create("public-task", root.ID, "保持日期的前置", &planningbiz.Schedule{StartDate: "2026-12-02", DueDate: "2026-12-02"})
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, partial.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{
			Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+partial.ID),
			Set:      []planningbiz.TaskDependency{{PredecessorID: boundary.ID, Kind: "finish_to_start"}},
		})
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{
			NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: planningbiz.Schedule{EstimateMinutes: &estimate}}},
			Milestones:    []planning.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	readPlan := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(scheduler), project.ID, root.ID)
		must(t, err)
		return plan
	}
	findRow := func(plan planningbiz.RecordPlan, rowID string) planningbiz.RecordPlanRow {
		t.Helper()
		for _, row := range plan.Rows {
			if row.ID == rowID {
				return row
			}
		}
		t.Fatalf("missing plan row %s", rowID)
		return planningbiz.RecordPlanRow{}
	}
	input := planningbiz.RecordPlanScheduleInput{
		Direction: "forward", AnchorDate: "2026-12-01", FixedRowIDs: []string{"record:" + boundary.ID},
	}
	apply := func() planningbiz.RecordPlanScheduleApplyResult {
		t.Helper()
		preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
		must(t, err)
		result, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
		})
		must(t, err)
		return result
	}
	undo := func(actor testworld.Actor, applicationID string) (planningbiz.RecordPlanScheduleApplyResult, error) {
		return repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(actor), project.ID, root.ID, applicationID)
	}
	before := readPlan()
	applied := apply()
	if applied.ApplicationID == "" || applied.ChangedCount != 7 {
		t.Fatalf("apply did not issue a receipt for changed rows: %+v", applied)
	}
	noOp := apply()
	if noOp.ChangedCount != 0 || noOp.ApplicationID != "" {
		t.Fatalf("no-op wrote a receipt: %+v", noOp)
	}
	_, err = undo(admin, applied.ApplicationID)
	requireDomainError(t, err, http.StatusNotFound, "record_plan_schedule_application_not_found")

	beforeFailure := readPlan()
	_, err = db.ExecContext(ctx, `ALTER TABLE record_plan_schedule_applications
		ADD CONSTRAINT test_reject_undo_receipt CHECK (undo_result IS NULL) NOT VALID`)
	must(t, err)
	if _, err := undo(scheduler, applied.ApplicationID); err == nil {
		t.Fatal("expected receipt completion to fail")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE record_plan_schedule_applications DROP CONSTRAINT test_reject_undo_receipt`)
	must(t, err)
	if !reflect.DeepEqual(readPlan(), beforeFailure) {
		t.Fatal("failed receipt completion did not roll back undo writes")
	}

	title := "撤回之前修改前置标题"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, boundary.ID, workitemtx.UpdateRecordTxInput{
		Revision: boundary.Revision, Title: &title,
	})
	must(t, err)
	raceCtx, cancelRace := context.WithTimeout(ctx, 15*time.Second)
	defer cancelRace()
	barrier, err := db.BeginTx(raceCtx, nil)
	must(t, err)
	defer barrier.Rollback()
	var blocker int
	must(t, barrier.QueryRowContext(raceCtx, `SELECT pg_backend_pid() FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) FOR NO KEY UPDATE`, admin.TenantID, project.ID, partial.ID).Scan(&blocker))
	startUndo := func(result *planningbiz.RecordPlanScheduleApplyResult) <-chan error {
		done := make(chan error, 1)
		go func() {
			value, undoErr := repo.Planning.UndoRecordPlanSchedule(raceCtx, planningActor(scheduler), project.ID, root.ID, applied.ApplicationID)
			*result = value
			done <- undoErr
		}()
		return done
	}
	var undone, replay planningbiz.RecordPlanScheduleApplyResult
	first := startUndo(&undone)
	firstPID := pgfixture.WaitForBlockedStatement(t, raceCtx, db, blocker, "FOR NO KEY UPDATE OF r", first)
	second := startUndo(&replay)
	pgfixture.WaitForBlockedStatement(t, raceCtx, db, firstPID, "SELECT receipt, undo_result", second)
	must(t, barrier.Commit())
	must(t, <-first)
	must(t, <-second)
	if undone.ApplicationID != "" || undone.ChangedCount != applied.ChangedCount || undone.PlanRevision != applied.PlanRevision+1 {
		t.Fatalf("unexpected undo result: %+v", undone)
	}
	restored := readPlan()
	if !reflect.DeepEqual(restored.Settings.NodeSchedules, before.Settings.NodeSchedules) ||
		!reflect.DeepEqual(restored.Settings.Milestones, before.Settings.Milestones) {
		t.Fatalf("undo did not restore node schedules and preserve milestones: %+v", restored.Settings)
	}
	for _, record := range []workitemmodel.Record{partial, unscheduled} {
		id := "record:" + record.ID
		beforeRow, restoredRow := findRow(before, id), findRow(restored, id)
		if !reflect.DeepEqual(restoredRow.Schedule, beforeRow.Schedule) || restoredRow.RecordRevision != beforeRow.RecordRevision+2 {
			t.Fatalf("undo did not restore original nullable schedule: before=%+v after=%+v", beforeRow, restoredRow)
		}
	}
	if row := findRow(restored, "record:"+boundary.ID); row.Title != title || !reflect.DeepEqual(row.Schedule, (*planningbiz.Schedule)(boundary.Schedule)) {
		t.Fatalf("undo overwrote boundary activity: %+v", row)
	}
	if replay != undone {
		t.Fatalf("concurrent undo did not replay the same receipt: first=%+v replay=%+v", undone, replay)
	}
	t.Run("receipt rows resolve in the originating project", func(t *testing.T) {
		var entries, resolved int
		must(t, db.QueryRowContext(t.Context(), `SELECT count(*),count(r.id)
			FROM record_plan_schedule_applications a
			CROSS JOIN LATERAL jsonb_array_elements(a.receipt->'changes') change
			LEFT JOIN records r ON (r.tenant_id,r.project_id,r.id) =
				(a.tenant_id,a.project_id,split_part(change->>'rowId',':',2)::uuid)
			WHERE (a.tenant_id,a.project_id,a.record_id,a.id)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, root.ID, applied.ApplicationID).Scan(&entries, &resolved))
		if entries != applied.ChangedCount || resolved != entries {
			t.Fatalf("receipt did not retain the scoped work item IDs: entries=%d resolved=%d", entries, resolved)
		}
	})

	var receipts, tasks, plans int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM record_plan_schedule_applications WHERE (tenant_id, project_id, record_id)=($1,$2,$3)),
		(SELECT count(*) FROM audit_events a JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
			WHERE (a.tenant_id,a.project_id,a.request_id)=($1,$2,$4) AND a.event_type='work_item.schedule_changed'),
		(SELECT count(*) FROM audit_events a JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
			WHERE (a.tenant_id,a.project_id,a.request_id)=($1,$2,$4) AND a.event_type='work_item.plan_updated')`,
		admin.TenantID, project.ID, root.ID, scheduler.RequestID).Scan(&receipts, &tasks, &plans))
	if receipts != 1 || tasks != 4 || plans != 2 {
		t.Fatalf("undo should atomically publish ordinary events once: receipts=%d tasks=%d plans=%d", receipts, tasks, plans)
	}

	touched := apply()
	touchedRow := findRow(readPlan(), "record:"+partial.ID)
	title = "排期后的编辑"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, partial.ID, workitemtx.UpdateRecordTxInput{
		Revision: touchedRow.RecordRevision, Title: &title,
	})
	must(t, err)
	afterEdit := readPlan()
	_, err = undo(scheduler, touched.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
	if !reflect.DeepEqual(readPlan(), afterEdit) {
		t.Fatal("stale undo wrote to the plan")
	}

	input.AnchorDate = "2026-12-02"
	input.Durations = []planningbiz.RecordPlanScheduleDuration{{RowID: "record:" + partial.ID, Workdays: 2}}
	anchored := apply()
	boundaryRow := findRow(readPlan(), "record:"+boundary.ID)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, boundary.ID, workitemtx.UpdateRecordTxInput{
		Revision: boundaryRow.RecordRevision, Schedule: &workitemmodel.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-03"},
	})
	must(t, err)
	_, err = undo(scheduler, anchored.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
}
