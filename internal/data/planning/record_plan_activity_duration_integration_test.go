package planning_test

import (
	"net/http"
	"reflect"
	"slices"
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

func TestRecordPlanPlannedDurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "实例计划工期")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:1], nil
	baseline := 2
	flow.Nodes[0].BaseDurationWorkdays = &baseline
	flow.Nodes[0].Restricted = true
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "工序", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "工期计划", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{Title: "主计划", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
	must(t, err)
	zero, duration := 0, 3
	beforeNode := planningbiz.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11", EstimateMinutes: &zero}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID), RecordPlanSettings: planningbiz.RecordPlanSettings{
			NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: beforeNode}},
		},
	})
	must(t, err)
	createTask := func(title string, schedule *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "step", OwnerID: root.ID, Title: title, Schedule: (*workitemmodel.Schedule)(schedule)}, "")
		must(t, err)
		return task
	}
	dependent := createTask("后序工序", &planningbiz.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"})
	undated := createTask("未排期工序", nil)
	nodeID, dependentID, undatedID := "node:"+root.ID+":intake", "record:"+dependent.ID, "record:"+undated.ID
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		TargetID: dependentID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, dependentID),
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: nodeID, Kind: "finish_to_start"}},
	})
	must(t, err)
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-14", Working: false}}})
	must(t, err)
	read := func(id string) planningbiz.RecordPlanRow {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == id })
		if index < 0 {
			t.Fatalf("plan omitted activity %s", id)
		}
		return plan.Rows[index]
	}
	request := func(id string, days *int) planningbiz.RecordPlanScheduleInput {
		return planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{RowID: id,
			PlannedDuration: &planningbiz.RecordPlanPlannedDuration{Workdays: days}}}
	}
	preview := func(input planningbiz.RecordPlanScheduleInput) planningbiz.RecordPlanSchedulePreview {
		t.Helper()
		result, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, input)
		must(t, err)
		return result
	}
	apply := func(input planningbiz.RecordPlanScheduleInput, reviewed planningbiz.RecordPlanSchedulePreview) planningbiz.RecordPlanScheduleApplyResult {
		t.Helper()
		result, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: reviewed.PreviewHash})
		must(t, err)
		if result.ApplicationID == "" || result.PlanRevision != reviewed.PlanRevision+1 {
			t.Fatalf("expected new plan revision and undo receipt: %+v", result)
		}
		return result
	}
	undo := func(id string) {
		t.Helper()
		_, err := repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, id)
		must(t, err)
	}
	set := request(nodeID, &duration)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, set)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	reviewed := preview(set)
	proposed := make(map[string]planning.RecordPlanScheduleItem, len(reviewed.Items))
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
	batch := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: "2026-12-10"}
	assertBatchDue := func(input planningbiz.RecordPlanScheduleInput, expected string) {
		t.Helper()
		proposed := preview(input)
		index := slices.IndexFunc(proposed.Items, func(item planning.RecordPlanScheduleItem) bool { return item.RowID == undatedID })
		if index < 0 || proposed.Items[index].Schedule.DueDate != expected || read(undatedID).Schedule != nil {
			t.Fatalf("expected batch preview due %s without writing dates: %+v", expected, proposed)
		}
	}
	assertBatchDue(batch, "2026-12-15")
	batch.Durations = []planningbiz.RecordPlanScheduleDuration{{RowID: undatedID, Workdays: 1}}
	assertBatchDue(batch, "2026-12-10")
	undo(undatedApplication.ApplicationID)
	if row := read(undatedID); row.Schedule != nil || row.PlannedDurationWorkdays != nil {
		t.Fatalf("undo duration-only edit changed an undated activity: %+v", row)
	}
}
