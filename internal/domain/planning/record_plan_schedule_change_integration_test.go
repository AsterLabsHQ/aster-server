package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/planningfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestRecordPlanActivityScheduleChangeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	scheduler := admin
	scheduler.RequestID = "activity-schedule-change"
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "活动联动排期")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "限制编辑任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "活动联动排期", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	calendar, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{
			{Date: "2026-12-10", Working: false},
			{Date: "2026-12-12", Working: true},
		},
	})
	must(t, err)
	create := func(kind, owner, title string, schedule *planning.Schedule) workitemcontract.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{
			TypeID: kind, OwnerID: owner, Title: title, Schedule: (*workitemcontract.Schedule)(schedule),
		}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "", "交付计划", nil)
	createTask := func(kind, title, start, due string, estimate *int) workitemcontract.Record {
		return create(kind, root.ID, title, &planning.Schedule{StartDate: start, DueDate: due, EstimateMinutes: estimate})
	}
	estimate := 75
	boundary := createTask("public-task", "外围前置", "2026-12-04", "2026-12-04", nil)
	source := createTask("public-task", "调整排期", "2026-12-07", "2026-12-08", &estimate)
	follower := createTask("public-task", "后续任务", "2026-12-09", "2026-12-09", nil)
	tail := createTask("public-task", "汇总任务", "2026-12-09", "2026-12-09", nil)
	unrelated := createTask("locked-task", "无关只读任务", "2026-12-15", "2026-12-15", nil)
	rowID := func(record workitemcontract.Record) string { return "record:" + record.ID }
	link := func(target, predecessor workitemcontract.Record, kind string) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID,
			planning.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+target.ID),
				Set:      []planning.TaskDependency{{PredecessorID: predecessor.ID, Kind: kind}},
			})
		must(t, err)
	}
	link(source, boundary, "finish_to_start")
	link(follower, source, "finish_to_start")
	link(tail, follower, "finish_to_finish")
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planning.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: planning.RecordPlanSettings{
			Milestones: []planning.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	readPlan := func() planning.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(scheduler), project.ID, root.ID)
		must(t, err)
		return plan
	}
	preview := func(input planning.RecordPlanScheduleInput) (planning.RecordPlanSchedulePreview, error) {
		return repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	}
	apply := func(input planning.RecordPlanScheduleInput, hash string) (planning.RecordPlanScheduleApplyResult, error) {
		return repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, planning.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: hash,
		})
	}
	assertItem := func(result planning.RecordPlanSchedulePreview, record workitemcontract.Record, workdays int, start, finish, reason string, relativeTo []string) {
		t.Helper()
		index := slices.IndexFunc(result.Items, func(item planning.RecordPlanScheduleItem) bool { return item.RowID == rowID(record) })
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
	assertApplied := func(input planning.RecordPlanScheduleInput, proposed planning.RecordPlanSchedulePreview, before planning.RecordPlan) planning.RecordPlan {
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
			index := slices.IndexFunc(proposed.Items, func(item planning.RecordPlanScheduleItem) bool { return item.RowID == row.ID })
			if index < 0 {
				if row.Kind == "task" || row.Kind == "node" {
					assertUnchangedActivityWithFreshProof(t, previous, row)
				} else if !reflect.DeepEqual(previous, row) {
					t.Fatalf("row outside the impact set changed: %s", row.ID)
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
	forward := planning.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(source), Date: "2026-12-09", Workdays: &workdays},
	}
	beforeBoundary := forward
	beforeBoundary.Change = &planning.RecordPlanScheduleChange{RowID: rowID(source), Date: boundary.Schedule.DueDate}
	_, err = preview(beforeBoundary)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_change_conflict")
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planning.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(unrelated), Date: unrelated.Schedule.StartDate},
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
	noOpInput.Change = &planning.RecordPlanScheduleChange{RowID: rowID(source), Workdays: &workdays}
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

	backward := planning.RecordPlanScheduleInput{
		Direction: "backward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(tail), Date: "2026-12-12"},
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
	restricted := planning.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(source), Date: "2026-12-14"},
	}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, restricted)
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
