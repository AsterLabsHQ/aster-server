package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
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
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{
			{Date: "2026-12-10", Working: false},
			{Date: "2026-12-12", Working: true},
		},
	})
	must(t, err)
	create := func(kind, owner, title string, schedule *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, OwnerID: owner, Title: title, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "", "交付计划", nil)
	createTask := func(kind, title, start, due string, estimate *int) workitemmodel.Record {
		return create(kind, root.ID, title, &planningbiz.Schedule{StartDate: start, DueDate: due, EstimateMinutes: estimate})
	}
	estimate := 75
	boundary := createTask("public-task", "外围前置", "2026-12-04", "2026-12-04", nil)
	source := createTask("public-task", "调整排期", "2026-12-07", "2026-12-08", &estimate)
	follower := createTask("public-task", "后续任务", "2026-12-09", "2026-12-09", nil)
	tail := createTask("public-task", "汇总任务", "2026-12-09", "2026-12-09", nil)
	unrelated := createTask("locked-task", "无关只读任务", "2026-12-15", "2026-12-15", nil)
	rowID := func(record workitemmodel.Record) string { return "record:" + record.ID }
	link := func(target, predecessor workitemmodel.Record, kind string) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID,
			planningbiz.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+target.ID),
				Set:      []planningbiz.TaskDependency{{PredecessorID: predecessor.ID, Kind: kind}},
			})
		must(t, err)
	}
	link(source, boundary, "finish_to_start")
	link(follower, source, "finish_to_start")
	link(tail, follower, "finish_to_finish")
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{
			Milestones: []planning.RecordPlanMilestone{{ID: "ship", Title: "交付", Date: "2026-12-16"}},
		},
	})
	must(t, err)
	readPlan := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(scheduler), project.ID, root.ID)
		must(t, err)
		return plan
	}
	preview := func(input planningbiz.RecordPlanScheduleInput) (planningbiz.RecordPlanSchedulePreview, error) {
		return repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, input)
	}
	apply := func(input planningbiz.RecordPlanScheduleInput, hash string) (planningbiz.RecordPlanScheduleApplyResult, error) {
		return repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(scheduler), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: hash,
		})
	}
	assertItem := func(result planningbiz.RecordPlanSchedulePreview, record workitemmodel.Record, workdays int, start, finish, reason string, relativeTo []string) {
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
	assertApplied := func(input planningbiz.RecordPlanScheduleInput, proposed planningbiz.RecordPlanSchedulePreview, before planningbiz.RecordPlan) planningbiz.RecordPlan {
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
	forward := planningbiz.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(source), Date: "2026-12-09", Workdays: &workdays},
	}
	beforeBoundary := forward
	beforeBoundary.Change = &planning.RecordPlanScheduleChange{RowID: rowID(source), Date: boundary.Schedule.DueDate}
	_, err = preview(beforeBoundary)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_change_conflict")
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planningbiz.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(unrelated), Date: unrelated.Schedule.StartDate},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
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

	backward := planningbiz.RecordPlanScheduleInput{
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
	restricted := planningbiz.RecordPlanScheduleInput{
		Direction: "forward",
		Change:    &planning.RecordPlanScheduleChange{RowID: rowID(source), Date: "2026-12-14"},
	}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, restricted)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	if !strings.Contains(err.Error(), unrelated.Title) {
		t.Fatalf("the denial does not name the locked activity: %v", err)
	}
	if !reflect.DeepEqual(beforeForbidden, readPlan()) {
		t.Fatal("rejected preview changed a record or plan revision")
	}

	// An editor may also move a workflow node that they can see.
	nodeRow := "node:" + root.ID + ":intake"
	nodeChange := planningbiz.RecordPlanScheduleInput{Direction: "forward",
		Change: &planning.RecordPlanScheduleChange{RowID: nodeRow, Date: "2026-12-07", Workdays: &workdays}}
	nodePreview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, nodeChange)
	must(t, err)
	nodeResult, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: nodeChange, PreviewHash: nodePreview.PreviewHash})
	must(t, err)
	nodeDates := func() *planningbiz.Schedule {
		t.Helper()
		for _, row := range readPlan().Rows {
			if row.ID == nodeRow {
				return row.Schedule
			}
		}
		t.Fatal("the plan omitted the node")
		return nil
	}
	if dates := nodeDates(); dates == nil || dates.StartDate != "2026-12-07" || dates.DueDate != "2026-12-09" {
		t.Fatalf("node dates after the editor's change: %+v", dates)
	}
	_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, nodeResult.ApplicationID)
	must(t, err)
	if dates := nodeDates(); dates != nil {
		t.Fatalf("undo left dates on the node: %+v", dates)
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
