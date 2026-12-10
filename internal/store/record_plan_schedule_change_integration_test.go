package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRecordPlanActivityScheduleChangeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	scheduler := admin
	scheduler.RequestID = "activity-schedule-change"
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "活动联动排期")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		store.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "限制编辑任务", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "活动联动排期", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	calendar, err := store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{
			{Date: "2026-12-10", Working: false},
			{Date: "2026-12-12", Working: true},
		},
	})
	must(t, err)
	create := func(kind, owner, title string, schedule *store.Schedule) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, OwnerID: owner, Title: title, Schedule: schedule,
		}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "", "交付计划", nil)
	createTask := func(kind, title, start, due string, estimate *int) store.Record {
		return create(kind, root.ID, title, &store.Schedule{StartDate: start, DueDate: due, EstimateMinutes: estimate})
	}
	estimate := 75
	boundary := createTask("public-task", "外围前置", "2026-12-04", "2026-12-04", nil)
	source := createTask("public-task", "调整排期", "2026-12-07", "2026-12-08", &estimate)
	follower := createTask("public-task", "后续任务", "2026-12-09", "2026-12-09", nil)
	tail := createTask("public-task", "汇总任务", "2026-12-09", "2026-12-09", nil)
	unrelated := createTask("locked-task", "无关只读任务", "2026-12-15", "2026-12-15", nil)
	rowID := func(record store.Record) string { return "record:" + record.ID }
	link := func(target, predecessor store.Record, kind string) {
		t.Helper()
		_, err := store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, project.ID, root.ID, target.ID,
			store.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+target.ID),
				Set:      []store.TaskDependency{{PredecessorID: predecessor.ID, Kind: kind}},
			})
		must(t, err)
	}
	link(source, boundary, "finish_to_start")
	link(follower, source, "finish_to_start")
	link(tail, follower, "finish_to_finish")
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: store.RecordPlanSettings{
			Milestones: []store.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	readPlan := func() store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, scheduler, project.ID, root.ID)
		must(t, err)
		return plan
	}
	preview := func(input store.RecordPlanScheduleInput) (store.RecordPlanSchedulePreview, error) {
		return store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, scheduler, project.ID, root.ID, input)
	}
	apply := func(input store.RecordPlanScheduleInput, hash string) (store.RecordPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, scheduler, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: hash,
		})
	}
	assertItem := func(result store.RecordPlanSchedulePreview, record store.Record, workdays int, start, finish, reason string, relativeTo []string) {
		t.Helper()
		index := slices.IndexFunc(result.Items, func(item store.RecordPlanScheduleItem) bool { return item.RowID == rowID(record) })
		if index < 0 {
			t.Fatalf("preview omitted %s: %+v", record.Title, result.Items)
		}
		item := result.Items[index]
		if item.Schedule.StartDate != start || item.Schedule.DueDate != finish || item.Workdays != workdays ||
			!item.Changed || item.Reason != reason || !slices.Equal(item.RelatedRowIDs, relativeTo) {
			t.Fatalf("unexpected %s preview: %+v", record.Title, item)
		}
		if !reflect.DeepEqual(item.Schedule.EstimateMinutes, record.Schedule.EstimateMinutes) {
			t.Fatalf("preview changed effort for %s: %+v", record.Title, item)
		}
	}
	assertApplied := func(input store.RecordPlanScheduleInput, proposed store.RecordPlanSchedulePreview, before store.RecordPlan) store.RecordPlan {
		t.Helper()
		result, err := apply(input, proposed.PreviewHash)
		must(t, err)
		if result.ChangedCount != len(proposed.Items) || result.CalendarRevision != calendar.Revision ||
			result.RecordRevision != before.RecordRevision || result.PlanRevision != before.Settings.Revision {
			t.Fatalf("unexpected apply result: %+v", result)
		}
		after := readPlan()
		if len(after.Rows) != len(before.Rows) || !reflect.DeepEqual(after.Settings, before.Settings) {
			t.Fatalf("activity schedule change affected other plan settings: %+v", after.Settings)
		}
		for i, row := range after.Rows {
			previous := before.Rows[i]
			if row.ID != previous.ID {
				t.Fatalf("plan row order changed: %s -> %s", previous.ID, row.ID)
			}
			index := slices.IndexFunc(proposed.Items, func(item store.RecordPlanScheduleItem) bool { return item.RowID == row.ID })
			if index < 0 {
				if !reflect.DeepEqual(previous, row) {
					t.Fatalf("activity outside the impact set changed: %s", row.ID)
				}
				continue
			}
			if !reflect.DeepEqual(row.Schedule, &proposed.Items[index].Schedule) || row.RecordRevision != previous.RecordRevision+1 {
				t.Fatalf("activity schedule or revision differs from preview: %+v", row)
			}
		}
		return after
	}

	before := readPlan()
	workdays := 3
	forward := store.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &store.RecordPlanScheduleChange{RowID: rowID(source), Date: "2026-12-09", Workdays: &workdays},
	}
	beforeBoundary := forward
	beforeBoundary.Change = &store.RecordPlanScheduleChange{RowID: rowID(source), Date: boundary.Schedule.DueDate}
	_, err = preview(beforeBoundary)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_change_conflict")
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, store.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &store.RecordPlanScheduleChange{RowID: rowID(unrelated), Date: unrelated.Schedule.StartDate},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	proposed, err := preview(forward)
	must(t, err)
	if len(proposed.Items) != 3 || proposed.CalendarRevision != calendar.Revision ||
		proposed.RecordRevision != before.RecordRevision || proposed.PlanRevision != before.Settings.Revision {
		t.Fatalf("forward preview has wrong impact set or revisions: %+v", proposed)
	}
	assertItem(proposed, source, 3, "2026-12-09", "2026-12-12", "requested", nil)
	assertItem(proposed, follower, 1, "2026-12-14", "2026-12-14", "dependency", []string{rowID(source)})
	assertItem(proposed, tail, 1, "2026-12-14", "2026-12-14", "dependency", []string{rowID(follower)})
	if !reflect.DeepEqual(before, readPlan()) {
		t.Fatal("preview persisted dates or revisions")
	}
	forwardApplied := assertApplied(forward, proposed, before)
	_, err = apply(forward, proposed.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	noOpInput := forward
	noOpInput.Change = &store.RecordPlanScheduleChange{RowID: rowID(source), Workdays: &workdays}
	noOp, err := preview(noOpInput)
	must(t, err)
	if len(noOp.Items) != 1 || noOp.Items[0].Changed || noOp.Items[0].RowID != rowID(source) {
		t.Fatalf("duration-only no-op unexpectedly affects the plan: %+v", noOp.Items)
	}
	noOpResult, err := apply(noOpInput, noOp.PreviewHash)
	must(t, err)
	if noOpResult.ChangedCount != 0 || !reflect.DeepEqual(forwardApplied, readPlan()) {
		t.Fatal("no-op changed dates or revisions")
	}

	backward := store.RecordPlanScheduleInput{
		Direction: "backward",
		Change:    &store.RecordPlanScheduleChange{RowID: rowID(tail), Date: "2026-12-12"},
	}
	backwardPlan, err := preview(backward)
	must(t, err)
	if len(backwardPlan.Items) != 4 {
		t.Fatalf("backward preview has wrong impact set: %+v", backwardPlan.Items)
	}
	assertItem(backwardPlan, tail, 1, "2026-12-12", "2026-12-12", "requested", nil)
	assertItem(backwardPlan, follower, 1, "2026-12-12", "2026-12-12", "dependency", []string{rowID(tail)})
	assertItem(backwardPlan, source, 3, "2026-12-08", "2026-12-11", "dependency", []string{rowID(follower)})
	assertItem(backwardPlan, boundary, 1, "2026-12-07", "2026-12-07", "dependency", []string{rowID(source)})
	assertApplied(backward, backwardPlan, forwardApplied)

	link(unrelated, source, "finish_to_start")
	beforeForbidden := readPlan()
	restricted := store.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &store.RecordPlanScheduleChange{RowID: rowID(source), Date: "2026-12-14"},
	}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, restricted)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	if !reflect.DeepEqual(beforeForbidden, readPlan()) {
		t.Fatal("rejected preview changed a record or plan revision")
	}

	rows, err := db.QueryContext(ctx, `SELECT a.resource_id, o.event_id IS NOT NULL
		FROM audit_events a LEFT JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE (a.tenant_id,a.project_id,a.request_id) = ($1,$2,$3) AND a.event_type = 'work_item.schedule_changed'`,
		admin.TenantID, project.ID, scheduler.RequestID)
	must(t, err)
	defer rows.Close()
	auditCounts := make(map[string]int)
	for rows.Next() {
		var id string
		var inOutbox bool
		must(t, rows.Scan(&id, &inOutbox))
		if !inOutbox {
			t.Fatalf("activity schedule event missing outbox entry for %s", id)
		}
		auditCounts[id]++
	}
	must(t, rows.Err())
	wantAudit := map[string]int{boundary.ID: 1, source.ID: 2, follower.ID: 2, tail.ID: 2}
	if !reflect.DeepEqual(auditCounts, wantAudit) {
		t.Fatalf("expected schedule events only for applied changes: got %v, want %v", auditCounts, wantAudit)
	}
}
