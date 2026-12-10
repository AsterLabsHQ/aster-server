package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRecordPlanPlannedDurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "实例计划工期")
	must(t, err)
	config := nodeFlowConfiguration()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:1], nil
	baseline := 2
	flow.Nodes[0].BaseDurationWorkdays = &baseline
	flow.Nodes[0].Restricted = true
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "step", Key: "step", Name: "工序", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "工期计划", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "主计划", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
	must(t, err)
	zero, duration := 0, 3
	beforeNode := store.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11", EstimateMinutes: &zero}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID), RecordPlanSettings: store.RecordPlanSettings{
			NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: beforeNode}},
		},
	})
	must(t, err)
	createTask := func(title string, schedule *store.Schedule) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "step", OwnerID: root.ID, Title: title, Schedule: schedule}, "")
		must(t, err)
		return task
	}
	dependent := createTask("后序工序", &store.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"})
	undated := createTask("未排期工序", nil)
	nodeID, dependentID, undatedID := "node:"+root.ID+":intake", "record:"+dependent.ID, "record:"+undated.ID
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanActivityDependenciesInput{
		TargetID: dependentID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, dependentID),
		Set: []store.PlanActivityDependency{{PredecessorID: nodeID, Kind: "finish_to_start"}},
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-14", Working: false}}})
	must(t, err)
	read := func(id string) store.RecordPlanRow {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, root.ID)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.ID == id })
		if index < 0 {
			t.Fatalf("plan omitted activity %s", id)
		}
		return plan.Rows[index]
	}
	request := func(id string, days *int) store.RecordPlanScheduleInput {
		return store.RecordPlanScheduleInput{Direction: "forward", Change: &store.RecordPlanScheduleChange{RowID: id,
			PlannedDuration: &store.RecordPlanPlannedDuration{Workdays: days}}}
	}
	preview := func(input store.RecordPlanScheduleInput) store.RecordPlanSchedulePreview {
		t.Helper()
		result, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, input)
		must(t, err)
		return result
	}
	apply := func(input store.RecordPlanScheduleInput, reviewed store.RecordPlanSchedulePreview) store.RecordPlanScheduleApplyResult {
		t.Helper()
		result, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, admin, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: reviewed.PreviewHash})
		must(t, err)
		if result.ApplicationID == "" || result.PlanRevision != reviewed.PlanRevision+1 {
			t.Fatalf("expected new plan revision and undo receipt: %+v", result)
		}
		return result
	}
	undo := func(id string) {
		t.Helper()
		_, err := store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, admin, project.ID, root.ID, id)
		must(t, err)
	}
	set := request(nodeID, &duration)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, set)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	reviewed := preview(set)
	proposed := make(map[string]store.RecordPlanScheduleItem, len(reviewed.Items))
	for _, item := range reviewed.Items {
		proposed[item.RowID] = item
	}
	if len(proposed) != 2 || !proposed[nodeID].PlannedDurationChanged || proposed[nodeID].Schedule.DueDate != "2026-12-15" ||
		proposed[dependentID].Schedule.StartDate != "2026-12-16" || read(nodeID).PlannedDurationWorkdays != nil {
		t.Fatalf("unexpected duration preview: %+v", reviewed)
	}
	first := apply(set, reviewed)
	node := read(nodeID)
	if node.BaseDurationWorkdays == nil || *node.BaseDurationWorkdays != baseline || node.PlannedDurationWorkdays == nil ||
		*node.PlannedDurationWorkdays != duration || node.Schedule.EstimateMinutes == nil || *node.Schedule.EstimateMinutes != zero {
		t.Fatalf("baseline, instance duration and estimate must be independent: %+v", node)
	}
	undo(first.ApplicationID)
	if row := read(nodeID); row.PlannedDurationWorkdays != nil || !reflect.DeepEqual(row.Schedule, &beforeNode) {
		t.Fatalf("undo must restore the prior interval and missing override: %+v", row)
	}
	apply(set, preview(set))
	clear := request(nodeID, nil)
	appliedClear := apply(clear, preview(clear))
	if row := read(nodeID); row.PlannedDurationWorkdays != nil || !reflect.DeepEqual(row.Schedule, &beforeNode) {
		t.Fatalf("clear must restore baseline-based scheduling: %+v", row)
	}
	undo(appliedClear.ApplicationID)
	if row := read(nodeID); row.PlannedDurationWorkdays == nil || *row.PlannedDurationWorkdays != duration || row.Schedule.DueDate != "2026-12-15" {
		t.Fatalf("undo clear must restore both duration and dates: %+v", row)
	}

	setUndated := request(undatedID, &duration)
	undatedApplication := apply(setUndated, preview(setUndated))
	if row := read(undatedID); row.Schedule != nil || row.RecordRevision != undated.Revision || row.PlannedDurationWorkdays == nil ||
		*row.PlannedDurationWorkdays != duration {
		t.Fatalf("duration-only edit of an undated activity persisted unexpected dates: %+v", row)
	}
	batch := store.RecordPlanScheduleInput{Direction: "forward", AnchorDate: "2026-12-10"}
	assertBatchDue := func(input store.RecordPlanScheduleInput, expected string) {
		t.Helper()
		proposed := preview(input)
		index := slices.IndexFunc(proposed.Items, func(item store.RecordPlanScheduleItem) bool { return item.RowID == undatedID })
		if index < 0 || proposed.Items[index].Schedule.DueDate != expected || read(undatedID).Schedule != nil {
			t.Fatalf("expected batch preview due %s without writing dates: %+v", expected, proposed)
		}
	}
	assertBatchDue(batch, "2026-12-15")
	batch.Durations = []store.RecordPlanScheduleDuration{{RowID: undatedID, Workdays: 1}}
	assertBatchDue(batch, "2026-12-10")
	undo(undatedApplication.ApplicationID)
	if row := read(undatedID); row.Schedule != nil || row.PlannedDurationWorkdays != nil {
		t.Fatalf("undo duration-only edit changed an undated activity: %+v", row)
	}
}
