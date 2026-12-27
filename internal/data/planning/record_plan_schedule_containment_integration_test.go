package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanScheduleNodeLinkageOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	outsideNode := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "节点自动排期联动")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "执行任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "节点与任务联动排期", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, outsideNode.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		Title: "交付计划", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}, "developer": {editor.MemberID}, "qa": {editor.MemberID}},
	}, "")
	must(t, err)
	create := func(kind, title, ownerNode string, schedule *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: title, OwnerID: root.ID, OwnerNodeID: ownerNode, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return task
	}
	early := create("public-task", "前段作业", "build", nil)
	late := create("public-task", "后段作业", "build", nil)
	unlinked := create("public-task", "独立日期的作业", "build", &planningbiz.Schedule{StartDate: "2026-12-18", DueDate: "2026-12-18"})
	followup := create("public-task", "下游工作", "", nil)
	rowID := func(task workitemmodel.Record) string { return "record:" + task.ID }
	intakeID, buildID, reviewID := "node:"+root.ID+":intake", "node:"+root.ID+":build", "node:"+root.ID+":ship"
	setPrepDependency := func(task workitemmodel.Record, scheduleLinked bool) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
			TargetID: rowID(task), Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, rowID(task)),
			Set: []planningbiz.PlanActivityDependency{{PredecessorID: intakeID, Kind: "finish_to_start", ScheduleLinked: &scheduleLinked}},
		})
		must(t, err)
	}
	setPrepDependency(early, true)
	setPrepDependency(unlinked, false)
	minutes := 90
	reviewDate := planningbiz.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{NodeSchedules: []planning.RecordPlanNodeSchedule{
			{NodeID: "build", Schedule: planningbiz.Schedule{EstimateMinutes: &minutes}}, {NodeID: "ship", Schedule: reviewDate},
		}, Milestones: []planning.RecordPlanMilestone{{ID: "delivery", Title: "评审里程碑", Date: "2026-12-15"}}},
	})
	must(t, err)
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}},
	})
	must(t, err)
	readPlan := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	saveRules := func(rules []planningbiz.RecordPlanDateRule) {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
		must(t, err)
		_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{
			RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &rules,
		})
		must(t, err)
	}
	setBinding := func(task workitemmodel.Record, node string) {
		t.Helper()
		binding, err := repo.Planning.GetRecordTaskNodeBinding(ctx, planningActor(admin), project.ID, root.ID, task.ID)
		must(t, err)
		_, err = repo.Planning.SetRecordTaskNode(ctx, planningActor(admin), project.ID, root.ID, task.ID, planningbiz.SetRecordTaskNodeInput{
			BindingRevision: binding.BindingRevision, NodeID: node,
		})
		must(t, err)
	}
	forward := planningbiz.RecordPlanScheduleInput{
		Direction: "forward", AnchorDate: "2026-12-07", FixedRowIDs: []string{reviewID, rowID(unlinked)},
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: rowID(early), Workdays: 2}, {RowID: rowID(late), Workdays: 2}},
	}
	backward := forward
	backward.Direction, backward.AnchorDate = "backward", "2026-12-18"
	preview := func(input planningbiz.RecordPlanScheduleInput) planningbiz.RecordPlanSchedulePreview {
		t.Helper()
		result, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, input)
		must(t, err)
		return result
	}
	apply := func(input planningbiz.RecordPlanScheduleInput, proposed planningbiz.RecordPlanSchedulePreview) (planningbiz.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: input, PreviewHash: proposed.PreviewHash,
		})
	}
	undo := func(applicationID string) (planningbiz.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, applicationID)
	}
	assertDates := func(p planningbiz.RecordPlanSchedulePreview, id, start, finish string) planning.RecordPlanScheduleItem {
		t.Helper()
		for _, item := range p.Items {
			if item.RowID == id {
				if item.Schedule.StartDate != start || item.Schedule.DueDate != finish {
					t.Fatalf("%s has %s–%s, want %s–%s", item.Title, item.Schedule.StartDate, item.Schedule.DueDate, start, finish)
				}
				return item
			}
		}
		t.Fatalf("plan row %s is missing", id)
		return planning.RecordPlanScheduleItem{}
	}
	assertFixed := func(p planningbiz.RecordPlanSchedulePreview, id, date string) {
		t.Helper()
		item := assertDates(p, id, date, date)
		if !item.Fixed || item.Changed {
			t.Fatalf("fixed activity changed: %+v", item)
		}
	}
	assertEnvelope := func(p planningbiz.RecordPlanSchedulePreview, start, finish string, workdays int) {
		t.Helper()
		item := assertDates(p, buildID, start, finish)
		if item.Reason != "node_task_containment" || item.Workdays != workdays || item.Schedule.EstimateMinutes == nil || *item.Schedule.EstimateMinutes != minutes {
			t.Fatalf("node coverage lost its reason, workdays or estimate: %+v", item)
		}
		assertFixed(p, reviewID, "2026-12-15")
		assertFixed(p, rowID(unlinked), "2026-12-18")
	}
	childRules := []planningbiz.RecordPlanDateRule{
		{SourceRowID: intakeID, SourceDate: "finish", TargetRowID: rowID(late), TargetDate: "start", OffsetWorkdays: 2},
	}
	saveRules(childRules)
	baseline := preview(forward)
	assertDates(baseline, buildID, "2026-12-09", "2026-12-09")
	assertDates(baseline, rowID(late), "2026-12-11", "2026-12-14")

	saveRules(append(childRules,
		planningbiz.RecordPlanDateRule{SourceRowID: intakeID, SourceDate: "finish", TargetRowID: buildID, TargetDate: "start"},
		planningbiz.RecordPlanDateRule{SourceRowID: buildID, SourceDate: "finish", TargetRowID: rowID(followup), TargetDate: "start"},
	))
	before := readPlan()
	denied, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(outsideNode), project.ID, root.ID, forward)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	if len(denied.Items) != 0 || denied.PreviewHash != "" {
		t.Fatalf("restricted node preview disclosed dates: %+v", denied)
	}
	planned := preview(forward)
	assertEnvelope(planned, "2026-12-09", "2026-12-14", 4)
	assertDates(planned, rowID(early), "2026-12-09", "2026-12-10")
	assertDates(planned, rowID(late), "2026-12-11", "2026-12-14")
	assertDates(planned, rowID(followup), "2026-12-15", "2026-12-15")
	back := preview(backward)
	assertEnvelope(back, "2026-12-11", "2026-12-14", 2)
	assertDates(back, rowID(early), "2026-12-11", "2026-12-14")
	assertDates(back, rowID(late), "2026-12-11", "2026-12-14")
	if !reflect.DeepEqual(readPlan(), before) {
		t.Fatal("previews wrote to the plan")
	}
	conflictingFixed := forward
	conflictingFixed.AnchorDate = "2026-12-09"
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, conflictingFixed)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_fixed_conflict")
	if !reflect.DeepEqual(readPlan(), before) {
		t.Fatal("conflicting preview wrote to the plan")
	}

	result, err := apply(forward, planned)
	must(t, err)
	if result.ApplicationID == "" || result.PlanRevision != planned.PlanRevision+1 {
		t.Fatalf("applied result has no receipt or wrong revision: %+v", result)
	}
	stored := make(map[string]*planningmodel.Schedule, len(planned.Items))
	for _, row := range readPlan().Rows {
		stored[row.ID] = row.Schedule
	}
	for _, desired := range planned.Items {
		if desired.Changed && !reflect.DeepEqual(stored[desired.RowID], &desired.Schedule) {
			t.Fatalf("applied row differs from preview: %+v", desired)
		}
	}
	undone, err := undo(result.ApplicationID)
	must(t, err)
	replay, err := undo(result.ApplicationID)
	must(t, err)
	restored := readPlan()
	if replay != undone || undone.ChangedCount != result.ChangedCount || !reflect.DeepEqual(restored.Settings.NodeSchedules, before.Settings.NodeSchedules) ||
		!reflect.DeepEqual(restored.Settings.Milestones, before.Settings.Milestones) {
		t.Fatalf("undo failed to restore the original schedules or preserve the milestone: %+v", undone)
	}
	for _, row := range restored.Rows {
		if row.ID == rowID(early) || row.ID == rowID(late) || row.ID == rowID(followup) {
			if row.Schedule != nil {
				t.Fatalf("undo did not restore an unplanned task: %+v", row)
			}
		}
	}

	stale := preview(forward)
	exactBeforeUnbind := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{
		RowID: rowID(early), Schedule: &planningmodel.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-10"},
		ExpectedScheduleRevision: planScheduleProofFixture(t, repo, admin, project.ID, root.ID, rowID(early)),
	}}
	setBinding(late, "")
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, exactBeforeUnbind)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")
	_, err = apply(forward, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	onlyEarly := preview(forward)
	assertEnvelope(onlyEarly, "2026-12-09", "2026-12-10", 2)
	assertDates(onlyEarly, rowID(late), "2026-12-11", "2026-12-14")
	result, err = apply(forward, onlyEarly)
	must(t, err)
	setBinding(late, "build")
	afterBinding := readPlan()
	_, err = undo(result.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
	if !reflect.DeepEqual(readPlan(), afterBinding) {
		t.Fatal("stale undo wrote to the plan")
	}

	{
		before := readPlan()
		current, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, early.ID)
		must(t, err)
		minutes := 35
		estimate := planningmodel.Schedule{StartDate: current.Schedule.StartDate, DueDate: current.Schedule.DueDate, EstimateMinutes: &minutes}
		exact := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{
			RowID: rowID(early), Schedule: &estimate, ExpectedScheduleRevision: planScheduleProofFixture(t, repo, admin, project.ID, root.ID, rowID(early)),
		}}
		estimatePreview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, exact)
		must(t, err)
		if len(estimatePreview.Items) != 1 || !estimatePreview.Items[0].Changed || !reflect.DeepEqual(estimatePreview.Items[0].Schedule, estimate) {
			t.Fatalf("estimate-only edit affected coverage: %+v", estimatePreview)
		}
		workdays := 2
		noOp := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{
			RowID: rowID(early), Workdays: &workdays,
		}}
		noOpPreview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, noOp)
		must(t, err)
		if len(noOpPreview.Items) != 1 || noOpPreview.Items[0].Changed {
			t.Fatalf("unchanged duration affected coverage: %+v", noOpPreview)
		}

		change := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{
			RowID: rowID(early), Date: "2026-12-14",
		}}
		// This member cannot see the dates of the node, so it is not part of their result.
		partial, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(outsideNode), project.ID, root.ID, change)
		must(t, err)
		assertDates(partial, rowID(early), "2026-12-14", "2026-12-15")
		if slices.ContainsFunc(partial.Items, func(item planning.RecordPlanScheduleItem) bool {
			return item.RowID == buildID || slices.Contains(item.RelatedRowIDs, buildID)
		}) {
			t.Fatalf("a single change disclosed a restricted node: %+v", partial)
		}
		proposed := preview(change)
		earlyDates := assertDates(proposed, rowID(early), "2026-12-14", "2026-12-15")
		if earlyDates.Reason != "requested" {
			t.Fatalf("child was not the requested activity: %+v", earlyDates)
		}
		parent := assertDates(proposed, buildID, "2026-12-09", "2026-12-15")
		if parent.Reason != "node_task_containment" {
			t.Fatalf("parent did not report coverage: %+v", parent)
		}
		if sibling := assertDates(proposed, rowID(late), "2026-12-11", "2026-12-14"); sibling.Changed {
			t.Fatalf("unaffected sibling was moved: %+v", sibling)
		}
		assertDates(proposed, rowID(followup), "2026-12-16", "2026-12-16")
		if !reflect.DeepEqual(readPlan(), before) {
			t.Fatal("single activity preview wrote to the plan")
		}
		applied, err := apply(change, proposed)
		must(t, err)
		if applied.ApplicationID == "" || applied.PlanRevision != proposed.PlanRevision+1 || applied.ChangedCount < 3 {
			t.Fatalf("unexpected single activity application: %+v", applied)
		}
		undone, err := undo(applied.ApplicationID)
		must(t, err)
		replay, err := undo(applied.ApplicationID)
		must(t, err)
		if replay != undone || undone.ChangedCount != applied.ChangedCount {
			t.Fatalf("could not replay the single change undo: %+v, %+v", undone, replay)
		}
		for index, row := range readPlan().Rows {
			if row.ID != before.Rows[index].ID || !reflect.DeepEqual(row.Schedule, before.Rows[index].Schedule) {
				t.Fatalf("undo did not restore activity schedule: %+v", row)
			}
		}

		applied, err = apply(change, preview(change))
		must(t, err)
		setBinding(late, "")
		afterRebinding := readPlan()
		_, err = undo(applied.ApplicationID)
		requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")
		if !reflect.DeepEqual(readPlan(), afterRebinding) {
			t.Fatal("stale single activity undo wrote to the plan")
		}
	}
	create("private-task", "权限外的节点任务", "build", nil)
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, forward)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
