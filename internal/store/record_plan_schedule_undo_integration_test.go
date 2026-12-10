package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanScheduleUndoOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	scheduler := store.Principal{TenantID: admin.TenantID, MemberID: "chen", RequestID: "undo-plan-test"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "排期撤回")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "排期撤回", SpaceID: space.ID}, release.Revision)
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, scheduler.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, scheduler.MemberID, "admin")
	must(t, err)

	create := func(typeID, ownerID, title string, schedule *store.Schedule) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: typeID, OwnerID: ownerID, Title: title, Schedule: schedule,
		}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "", "交付计划", nil)
	estimate := 75
	partial := create("public-task", root.ID, "已有单边日期", &store.Schedule{DueDate: "2026-12-08", EstimateMinutes: &estimate})
	unscheduled := create("public-task", root.ID, "尚未排期", nil)
	boundary := create("public-task", root.ID, "保持日期的前置", &store.Schedule{StartDate: "2026-12-02", DueDate: "2026-12-02"})
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, project.ID, root.ID, partial.ID,
		store.UpdateRecordPlanTaskDependenciesInput{
			Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+partial.ID),
			Set:      []store.TaskDependency{{PredecessorID: boundary.ID, Kind: "finish_to_start"}},
		})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: store.RecordPlanSettings{
			NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: store.Schedule{EstimateMinutes: &estimate}}},
			Milestones:    []store.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	readPlan := func() store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, scheduler, project.ID, root.ID)
		must(t, err)
		return plan
	}
	findRow := func(plan store.RecordPlan, rowID string) store.RecordPlanRow {
		t.Helper()
		for _, row := range plan.Rows {
			if row.ID == rowID {
				return row
			}
		}
		t.Fatalf("missing plan row %s", rowID)
		return store.RecordPlanRow{}
	}
	input := store.RecordPlanScheduleInput{
		Direction: "forward", AnchorDate: "2026-12-01", FixedRowIDs: []string{"record:" + boundary.ID},
	}
	apply := func() store.RecordPlanScheduleApplyResult {
		t.Helper()
		preview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, scheduler, project.ID, root.ID, input)
		must(t, err)
		result, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, scheduler, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: preview.PreviewHash,
		})
		must(t, err)
		return result
	}
	undo := func(actor store.Principal, applicationID string) (store.RecordPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, actor, project.ID, root.ID, applicationID)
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
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, boundary.ID, store.UpdateRecordInput{
		Revision: boundary.Revision, Title: &title,
	})
	must(t, err)
	undone, err := undo(scheduler, applied.ApplicationID)
	must(t, err)
	if undone.ApplicationID != "" || undone.ChangedCount != applied.ChangedCount || undone.PlanRevision != applied.PlanRevision+1 {
		t.Fatalf("unexpected undo result: %+v", undone)
	}
	restored := readPlan()
	if !reflect.DeepEqual(restored.Settings.NodeSchedules, before.Settings.NodeSchedules) ||
		!reflect.DeepEqual(restored.Settings.Milestones, before.Settings.Milestones) {
		t.Fatalf("undo did not restore node schedules and preserve milestones: %+v", restored.Settings)
	}
	for _, record := range []store.Record{partial, unscheduled} {
		id := "record:" + record.ID
		beforeRow, restoredRow := findRow(before, id), findRow(restored, id)
		if !reflect.DeepEqual(restoredRow.Schedule, beforeRow.Schedule) || restoredRow.RecordRevision != beforeRow.RecordRevision+2 {
			t.Fatalf("undo did not restore original nullable schedule: before=%+v after=%+v", beforeRow, restoredRow)
		}
	}
	if row := findRow(restored, "record:"+boundary.ID); row.Title != title || !reflect.DeepEqual(row.Schedule, boundary.Schedule) {
		t.Fatalf("undo overwrote boundary activity: %+v", row)
	}
	replay, err := undo(scheduler, applied.ApplicationID)
	must(t, err)
	if replay != undone || !reflect.DeepEqual(readPlan(), restored) {
		t.Fatalf("undo replay changed state: first=%+v replay=%+v", undone, replay)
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
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, partial.ID, store.UpdateRecordInput{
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
	input.Durations = []store.RecordPlanScheduleDuration{{RowID: "record:" + partial.ID, Workdays: 2}}
	anchored := apply()
	boundaryRow := findRow(readPlan(), "record:"+boundary.ID)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, boundary.ID, store.UpdateRecordInput{
		Revision: boundaryRow.RecordRevision, Schedule: &store.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-03"},
	})
	must(t, err)
	_, err = undo(scheduler, anchored.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
}
