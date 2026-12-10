package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestCrossProjectPlanScheduleChangeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目单项联动")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "plan", Key: "plan", Name: "计划"},
		store.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "协作任务", IsTask: true},
		store.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "保护任务", IsTask: true,
			ActionPolicy: &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := createProject("上游"), createProject("下游")
	create := func(project store.Project, kind, owner, title string, dates *store.Schedule) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, OwnerID: owner, Title: title, Schedule: dates,
		}, "")
		must(t, err)
		return item
	}
	left := create(source, "plan", "", "上游计划", nil)
	right := create(target, "delivery", "", "交付计划", nil)
	original := &store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"}
	origin := create(source, "open-task", left.ID, "原计划活动", original)
	spare := create(source, "locked-task", left.ID, "无关联活动", &store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"})
	protected := create(target, "locked-task", right.ID, "受保护的下游", &store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"})
	from := store.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: left.ID, ActivityID: "record:" + origin.ID}
	node := func(nodeID string) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: target.ID, RootRecordID: right.ID, ActivityID: "node:" + right.ID + ":" + nodeID}
	}
	build, ship := node("build"), node("ship")
	linked := true
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ID, right.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: build.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, target.ID, right.ID, build.ActivityID), Predecessor: from, Kind: "finish_to_start", ScheduleLinked: &linked,
	})
	must(t, err)
	settings := store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{
		{NodeID: "intake", Schedule: store.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-04"}},
		{NodeID: "build", Schedule: store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{NodeID: "verify", Schedule: store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{NodeID: "quick", Schedule: store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{NodeID: "ship", Schedule: store.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"}},
	}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, target.ID, right.ID, store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, target.ID, right.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, target.ID, right.ID), RecordPlanSettings: settings})
	must(t, err)
	calendar, err := store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-10", Working: false}},
	})
	must(t, err)
	readTarget := func() store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, editor, target.ID, right.ID)
		must(t, err)
		return plan
	}
	readTask := func(project store.Project, task store.Record) store.Record {
		t.Helper()
		item, err := readWorkItemRecord(repo, ctx, editor, project.ID, task.ID)
		must(t, err)
		return item
	}
	beforeTarget := readTarget()
	preview := func(actor store.Principal, request store.CrossProjectPlanScheduleInput) (store.CrossProjectPlanSchedulePreview, error) {
		return store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, actor, request)
	}
	apply := func(request store.CrossProjectPlanScheduleInput, hash string) (store.CrossProjectPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, admin, store.ApplyCrossProjectPlanScheduleInput{
			CrossProjectPlanScheduleInput: request, PreviewHash: hash,
		})
	}
	itemFor := func(result store.CrossProjectPlanSchedulePreview, e store.CrossProjectPlanEndpoint) store.CrossProjectPlanScheduleItem {
		t.Helper()
		for _, part := range result.Plans {
			if part.ProjectID != e.ProjectID || part.RecordID != e.RootRecordID {
				continue
			}
			for _, item := range part.Items {
				if item.RowID == e.ActivityID {
					return item
				}
			}
		}
		t.Fatalf("preview omitted %+v: %+v", e, result.Plans)
		return store.CrossProjectPlanScheduleItem{}
	}
	input := store.CrossProjectPlanScheduleInput{
		Plans:     []store.CrossProjectPlanReference{{ProjectID: source.ID, RecordID: left.ID}, {ProjectID: target.ID, RecordID: right.ID}},
		Direction: "forward", Change: &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: from, Date: "2026-12-08", Keep: []store.CrossProjectPlanEndpoint{ship}},
	}
	assertForward := func(proposed store.CrossProjectPlanSchedulePreview) {
		t.Helper()
		if proposed.CalendarRevision != calendar.Revision || len(proposed.Plans) != 2 || len(proposed.Plans[0].Items)+len(proposed.Plans[1].Items) != 3 {
			t.Fatalf("expected original activity, linked node and kept successor only: %+v", proposed)
		}
		originItem, buildItem, shipItem := itemFor(proposed, from), itemFor(proposed, build), itemFor(proposed, ship)
		if originItem.Reason != "requested" || !originItem.Changed || originItem.Schedule.DueDate != "2026-12-09" {
			t.Fatalf("unexpected requested activity: %+v", originItem)
		}
		if buildItem.Reason != "dependency" || !buildItem.Changed || buildItem.Schedule.StartDate != "2026-12-11" ||
			!reflect.DeepEqual(buildItem.RelatedActivities, []store.CrossProjectPlanEndpoint{from}) || len(buildItem.RelatedRowIDs) != 0 {
			t.Fatalf("expected downstream date after the holiday with a project-qualified cause: %+v", buildItem)
		}
		if !shipItem.Fixed || shipItem.Changed || shipItem.Schedule.StartDate != "2026-12-15" {
			t.Fatalf("expected the last node to keep its chosen date: %+v", shipItem)
		}
	}
	first, err := preview(admin, input)
	must(t, err)
	assertForward(first)
	beforeOrigin := readTask(source, origin)
	if !reflect.DeepEqual(beforeOrigin.Schedule, original) || !reflect.DeepEqual(readTarget(), beforeTarget) {
		t.Fatal("preview wrote schedule dates")
	}
	conflict := input
	conflict.Change = &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: from, Date: input.Change.Date, Keep: []store.CrossProjectPlanEndpoint{build}}
	_, err = preview(admin, conflict)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_change_keep_conflict")
	wrongScope := input
	wrongScope.Change = &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: store.CrossProjectPlanEndpoint{
		ProjectID: target.ID, RootRecordID: right.ID, ActivityID: from.ActivityID,
	}, Date: input.Change.Date}
	_, err = preview(admin, wrongScope)
	requireStatus(t, err, http.StatusBadRequest)
	forbidden := input
	forbidden.Change = &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: store.CrossProjectPlanEndpoint{
		ProjectID: source.ID, RootRecordID: left.ID, ActivityID: "record:" + spare.ID,
	}, Date: spare.Schedule.StartDate}
	_, err = preview(editor, forbidden)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")

	scope, err := store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, admin, target.ID, right.ID)
	must(t, err)
	if beforeTarget.Settings.Revision != 0 {
		t.Fatal("the editor received the complete plan revision")
	}
	proof := func(endpoint store.CrossProjectPlanEndpoint) (store.RecordPlanScheduleScopeActivity, int64) {
		t.Helper()
		planIndex := slices.IndexFunc(scope.Plans, func(plan store.RecordPlanScheduleScopePlan) bool {
			return plan.ProjectID == endpoint.ProjectID && plan.RecordID == endpoint.RootRecordID
		})
		if planIndex < 0 {
			t.Fatalf("full scheduling scope does not include the plan for %+v", endpoint)
		}
		plan := scope.Plans[planIndex]
		activityIndex := slices.IndexFunc(plan.Activities, func(activity store.RecordPlanScheduleScopeActivity) bool {
			return activity.RowID == endpoint.ActivityID
		})
		if activityIndex < 0 {
			t.Fatalf("full scheduling scope does not include activity %+v", endpoint)
		}
		return plan.Activities[activityIndex], plan.PlanRevision
	}
	originProof, _ := proof(from)
	estimateOnly := input
	minutes := 90
	estimated := planningkit.Schedule{StartDate: original.StartDate, DueDate: original.DueDate, EstimateMinutes: &minutes}
	estimateOnly.Change = &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: from,
		Schedule: &estimated, ExpectedRecordRevision: &originProof.RecordRevision,
	}
	estimatedPreview, err := preview(admin, estimateOnly)
	must(t, err)
	if len(estimatedPreview.Plans[0].Items)+len(estimatedPreview.Plans[1].Items) != 1 ||
		!reflect.DeepEqual(itemFor(estimatedPreview, from).Schedule, estimated) {
		t.Fatal("estimate-only change should affect the source task without propagating dates")
	}

	// A form-based node edit supports backward propagation to the task in a peer project.
	buildProof, targetPlanRevision := proof(build)
	backward := input
	backward.Direction = "backward"
	backward.Change = &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: build,
		Schedule:               &planningkit.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"},
		ExpectedRecordRevision: &buildProof.RecordRevision, ExpectedPlanRevision: &targetPlanRevision,
	}
	back, err := preview(admin, backward)
	must(t, err)
	if item := itemFor(back, from); item.Schedule.StartDate != "2026-12-04" || item.Schedule.DueDate != "2026-12-07" ||
		!reflect.DeepEqual(item.RelatedActivities, []store.CrossProjectPlanEndpoint{build}) {
		t.Fatalf("unexpected backward propagation: %+v", item)
	}
	stalePlanRevision := targetPlanRevision - 1
	backward.Change.ExpectedPlanRevision = &stalePlanRevision
	_, err = preview(admin, backward)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")

	credential := installLinkTestApplication(t, repo, admin, source, "跨项目单项应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = preview(app, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, "editor")
	must(t, err)
	_, err = preview(app, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	title := "无关联活动已改名"
	spare, err = updateRecordForTest(repo, ctx, admin, source.ID, spare.ID, store.UpdateRecordInput{Revision: spare.Revision, Title: &title})
	must(t, err)
	_, err = apply(input, first.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_preview")
	fresh, err := preview(admin, input)
	must(t, err)
	result, err := apply(input, fresh.PreviewHash)
	must(t, err)
	if result.ChangedCount != 2 || result.ApplicationID == "" || readTask(source, origin).Schedule.StartDate != "2026-12-08" {
		t.Fatalf("expected a receipt for both affected projects: %+v", result)
	}
	if unchanged := readTask(source, spare); unchanged.Revision != spare.Revision || unchanged.Title != title {
		t.Fatal("single-activity change wrote to an unaffected task")
	}
	undo, err := store.PlanningForTest(repo).UndoCrossProjectPlanSchedule(ctx, admin, result.ApplicationID)
	must(t, err)
	if undo.ChangedCount != 2 || !reflect.DeepEqual(readTask(source, origin).Schedule, original) ||
		!reflect.DeepEqual(readTarget().Settings.NodeSchedules, beforeTarget.Settings.NodeSchedules) {
		t.Fatal("batch undo failed to restore original cross-project dates")
	}

	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, admin, target.ID, right.ID, store.UpdateRecordPlanActivityDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, target.ID, right.ID, "record:"+protected.ID), TargetID: "record:" + protected.ID,
		Set: []store.PlanActivityDependency{{PredecessorID: build.ActivityID, Kind: "finish_to_start"}},
	})
	must(t, err)
	_, err = preview(editor, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
