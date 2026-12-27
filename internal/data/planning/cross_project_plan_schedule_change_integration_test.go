package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectPlanScheduleChangeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "跨项目单项联动")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "plan", Key: "plan", Name: "计划"},
		configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "locked-task", Key: "locked-task", Name: "保护任务", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := createProject("上游"), createProject("下游")
	create := func(project definitionmodel.Project, kind, owner, title string, dates *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, OwnerID: owner, Title: title, Schedule: (*workitemmodel.Schedule)(dates),
		}, "")
		must(t, err)
		return item
	}
	left := create(source, "plan", "", "上游计划", nil)
	right := create(target, "delivery", "", "交付计划", nil)
	original := &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"}
	origin := create(source, "open-task", left.ID, "原计划活动", original)
	spare := create(source, "locked-task", left.ID, "无关联活动", &planningbiz.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"})
	protected := create(target, "locked-task", right.ID, "受保护的下游", &planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"})
	from := planning.CrossProjectPlanEndpoint{ProjectID: source.ID, RootRecordID: left.ID, ActivityID: "record:" + origin.ID}
	node := func(nodeID string) planning.CrossProjectPlanEndpoint {
		return planning.CrossProjectPlanEndpoint{ProjectID: target.ID, RootRecordID: right.ID, ActivityID: "node:" + right.ID + ":" + nodeID}
	}
	build, ship := node("build"), node("ship")
	linked := true
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), target.ID, right.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: build.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, target.ID, right.ID, build.ActivityID), Predecessor: from, Kind: "finish_to_start", ScheduleLinked: &linked,
	})
	must(t, err)
	settings := planningbiz.RecordPlanSettings{NodeSchedules: []planning.RecordPlanNodeSchedule{
		{NodeID: "intake", Schedule: planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-04"}},
		{NodeID: "build", Schedule: planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{NodeID: "verify", Schedule: planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{NodeID: "quick", Schedule: planningbiz.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-09"}},
		{NodeID: "ship", Schedule: planningbiz.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"}},
	}}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), target.ID, right.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, target.ID, right.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, target.ID, right.ID), RecordPlanSettings: settings})
	must(t, err)
	calendar, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-10", Working: false}},
	})
	must(t, err)
	readTarget := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), target.ID, right.ID)
		must(t, err)
		return plan
	}
	readTask := func(project definitionmodel.Project, task workitemmodel.Record) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, task.ID)
		must(t, err)
		return item
	}
	beforeTarget := readTarget()
	preview := func(actor testworld.Actor, request planningbiz.CrossProjectPlanScheduleInput) (planningbiz.CrossProjectPlanSchedulePreview, error) {
		return repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(actor), request)
	}
	apply := func(request planningbiz.CrossProjectPlanScheduleInput, hash string) (planningbiz.CrossProjectPlanScheduleApplyResult, error) {
		return repo.PlanSchedule.ApplyCrossProjectPlanSchedule(ctx, planningActor(admin), planningbiz.ApplyCrossProjectPlanScheduleInput{
			CrossProjectPlanScheduleInput: request, PreviewHash: hash,
		})
	}
	itemFor := func(result planningbiz.CrossProjectPlanSchedulePreview, e planning.CrossProjectPlanEndpoint) planning.CrossProjectPlanScheduleItem {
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
		return planning.CrossProjectPlanScheduleItem{}
	}
	input := planningbiz.CrossProjectPlanScheduleInput{
		Plans:     []planning.CrossProjectPlanReference{{ProjectID: source.ID, RecordID: left.ID}, {ProjectID: target.ID, RecordID: right.ID}},
		Direction: "forward", Change: &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: from, Date: "2026-12-08", Keep: []planning.CrossProjectPlanEndpoint{ship}},
	}
	assertForward := func(proposed planningbiz.CrossProjectPlanSchedulePreview) {
		t.Helper()
		if proposed.CalendarRevision != calendar.Revision || len(proposed.Plans) != 2 || len(proposed.Plans[0].Items)+len(proposed.Plans[1].Items) != 3 {
			t.Fatalf("expected original activity, linked node and kept successor only: %+v", proposed)
		}
		originItem, buildItem, shipItem := itemFor(proposed, from), itemFor(proposed, build), itemFor(proposed, ship)
		if originItem.Reason != "requested" || !originItem.Changed || originItem.Schedule.DueDate != "2026-12-09" {
			t.Fatalf("unexpected requested activity: %+v", originItem)
		}
		if buildItem.Reason != "dependency" || !buildItem.Changed || buildItem.Schedule.StartDate != "2026-12-11" ||
			!reflect.DeepEqual(buildItem.RelatedActivities, []planning.CrossProjectPlanEndpoint{from}) || len(buildItem.RelatedRowIDs) != 0 {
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
	if !reflect.DeepEqual(beforeOrigin.Schedule, (*workitemmodel.Schedule)(original)) || !reflect.DeepEqual(readTarget(), beforeTarget) {
		t.Fatal("preview wrote schedule dates")
	}
	conflict := input
	conflict.Change = &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: from, Date: input.Change.Date, Keep: []planning.CrossProjectPlanEndpoint{build}}
	_, err = preview(admin, conflict)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_change_keep_conflict")
	wrongScope := input
	wrongScope.Change = &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: planning.CrossProjectPlanEndpoint{
		ProjectID: target.ID, RootRecordID: right.ID, ActivityID: from.ActivityID,
	}, Date: input.Change.Date}
	_, err = preview(admin, wrongScope)
	requireStatus(t, err, http.StatusBadRequest)
	forbidden := input
	forbidden.Change = &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: planning.CrossProjectPlanEndpoint{
		ProjectID: source.ID, RootRecordID: left.ID, ActivityID: "record:" + spare.ID,
	}, Date: spare.Schedule.StartDate}
	_, err = preview(editor, forbidden)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")

	scope, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(admin), target.ID, right.ID)
	must(t, err)
	if beforeTarget.Settings.Revision != 0 {
		t.Fatal("the editor received the complete plan revision")
	}
	proof := func(endpoint planning.CrossProjectPlanEndpoint) (planning.RecordPlanScheduleScopeActivity, int64) {
		t.Helper()
		planIndex := slices.IndexFunc(scope.Plans, func(plan planning.RecordPlanScheduleScopePlan) bool {
			return plan.ProjectID == endpoint.ProjectID && plan.RecordID == endpoint.RootRecordID
		})
		if planIndex < 0 {
			t.Fatalf("full scheduling scope does not include the plan for %+v", endpoint)
		}
		plan := scope.Plans[planIndex]
		activityIndex := slices.IndexFunc(plan.Activities, func(activity planning.RecordPlanScheduleScopeActivity) bool {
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
	estimated := planningmodel.Schedule{StartDate: original.StartDate, DueDate: original.DueDate, EstimateMinutes: &minutes}
	estimateOnly.Change = &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: from,
		Schedule: &estimated, ExpectedScheduleRevision: originProof.ScheduleRevision, ExpectedScopeRevision: scope.ScopeRevision,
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
	backward.Change = &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: build,
		Schedule:                 &planningmodel.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-08"},
		ExpectedScheduleRevision: buildProof.ScheduleRevision, ExpectedScopeRevision: scope.ScopeRevision,
	}
	back, err := preview(admin, backward)
	must(t, err)
	if item := itemFor(back, from); item.Schedule.StartDate != "2026-12-04" || item.Schedule.DueDate != "2026-12-07" ||
		!reflect.DeepEqual(item.RelatedActivities, []planning.CrossProjectPlanEndpoint{build}) {
		t.Fatalf("unexpected backward propagation: %+v", item)
	}
	if targetPlanRevision < 1 {
		t.Fatal("administrator did not receive complete plan revision")
	}
	backward.Change.ExpectedScheduleRevision = originProof.ScheduleRevision
	_, err = preview(admin, backward)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")

	credential := installLinkTestApplication(t, repo, admin, source, "跨项目单项应用", "editor",
		[]string{"work_items:read", "work_items:write"})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = preview(app, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = preview(app, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	// The exact origin has not changed. A peer duration change must still invalidate a draft.
	var previousDuration *int
	must(t, db.QueryRowContext(ctx, "SELECT base_duration_workdays FROM tasks WHERE (tenant_id,project_id,id)=($1,$2,$3)", admin.TenantID, target.ID, protected.ID).Scan(&previousDuration))
	setDuration := func(workdays any) {
		t.Helper()
		_, err := db.ExecContext(ctx, "UPDATE tasks SET base_duration_workdays=$4 WHERE (tenant_id,project_id,id)=($1,$2,$3)", admin.TenantID, target.ID, protected.ID, workdays)
		must(t, err)
	}
	setDuration(17)
	t.Run("peer_duration", func(t *testing.T) {
		_, err := preview(admin, estimateOnly)
		requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")
	})
	setDuration(previousDuration)
	_, err = preview(admin, estimateOnly)
	must(t, err)

	title := "无关联活动已改名"
	spare, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), source.ID, spare.ID, workitemtx.UpdateRecordTxInput{Revision: spare.Revision, Title: &title})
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
	undo, err := repo.Planning.UndoCrossProjectPlanSchedule(ctx, planningActor(admin), result.ApplicationID)
	must(t, err)
	if undo.ChangedCount != 2 || !reflect.DeepEqual(readTask(source, origin).Schedule, (*workitemmodel.Schedule)(original)) ||
		!reflect.DeepEqual(readTarget().Settings.NodeSchedules, beforeTarget.Settings.NodeSchedules) {
		t.Fatal("batch undo failed to restore original cross-project dates")
	}

	scope, err = repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(admin), source.ID, left.ID)
	must(t, err)
	originProof, _ = proof(from)
	estimateOnly.Change.ExpectedScheduleRevision = originProof.ScheduleRevision
	estimateOnly.Change.ExpectedScopeRevision = scope.ScopeRevision
	_, err = preview(admin, estimateOnly)
	must(t, err)
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), target.ID, right.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: ship.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, target.ID, right.ID, ship.ActivityID), Predecessor: from, Kind: "finish_to_start", ScheduleLinked: &linked,
	})
	must(t, err)
	_, err = preview(admin, estimateOnly)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_draft")

	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), target.ID, right.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, target.ID, right.ID, "record:"+protected.ID), TargetID: "record:" + protected.ID,
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: build.ActivityID, Kind: "finish_to_start"}},
	})
	must(t, err)
	_, err = preview(editor, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
}
