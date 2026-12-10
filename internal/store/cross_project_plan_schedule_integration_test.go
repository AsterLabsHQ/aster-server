package store_test

import (
	"fmt"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestCrossProjectPlanScheduleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目联合排期空间")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types[0].IsTask = true
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "date-task", Key: "date-task", Name: "排期任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	source, target, third := createProject("上游排期"), createProject("下游排期"), createProject("第三计划")
	create := func(project store.Project, recordType, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: recordType, Title: title}, "")
		must(t, err)
		return item
	}
	upstream := create(source, "date-task", "上游交付")
	downstream := create(target, "delivery", "下游流程")
	another := create(third, "date-task", "第三方输入")
	peer := func(project store.Project, task store.Record) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: project.ID, RootRecordID: task.ID, ActivityID: "record:" + task.ID}
	}
	build := "node:" + downstream.ID + ":build"
	intake := "node:" + downstream.ID + ":intake"
	ship := "node:" + downstream.ID + ":ship"
	sourceTask := peer(source, upstream)
	linked := true
	edit := store.UpdateCrossProjectPlanDependencyInput{
		TargetID: build, Revision: planActivityRevisionFixture(t, repo, admin, target.ID, downstream.ID, build), Predecessor: sourceTask, Kind: "finish_to_start",
	}
	updateEdge := func(input store.UpdateCrossProjectPlanDependencyInput) store.RecordPlanActivityDependencyResult {
		t.Helper()
		result, err := store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ID, downstream.ID, input)
		must(t, err)
		return result
	}
	changed := updateEdge(edit)
	localInput := store.RecordPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"}
	local, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, target.ID, downstream.ID, localInput)
	must(t, err)
	edit.Revision, edit.ScheduleLinked = changed.ActivityRevision, &linked
	changed = updateEdge(edit)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, target.ID, downstream.ID, localInput)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, admin, target.ID, downstream.ID, store.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: localInput, PreviewHash: local.PreviewHash,
	})
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")

	input := store.CrossProjectPlanScheduleInput{
		Plans: []store.CrossProjectPlanReference{
			{ProjectID: source.ID, RecordID: upstream.ID}, {ProjectID: target.ID, RecordID: downstream.ID},
		},
		AnchorDate: "2026-12-07", Direction: "forward",
		Durations: []store.CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: sourceTask, Workdays: 2}},
	}
	preview := func(actor store.Principal, input store.CrossProjectPlanScheduleInput) store.CrossProjectPlanSchedulePreview {
		t.Helper()
		result, err := store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, actor, input)
		must(t, err)
		return result
	}
	apply := func(actor store.Principal, input store.CrossProjectPlanScheduleInput, hash string) (store.CrossProjectPlanScheduleApplyResult, error) {
		return store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, actor, store.ApplyCrossProjectPlanScheduleInput{
			CrossProjectPlanScheduleInput: input, PreviewHash: hash,
		})
	}
	assertSchedule := func(plan store.CrossProjectPlanSchedulePreview, project, id, date string) {
		t.Helper()
		for _, part := range plan.Plans {
			for _, item := range part.Items {
				if part.ProjectID == project && item.RowID == id && item.Schedule.StartDate == date {
					return
				}
			}
		}
		t.Fatalf("expected activity %s in project %s to start %s, got %+v", id, project, date, plan.Plans)
	}
	forward := preview(admin, input)
	assertSchedule(forward, source.ID, sourceTask.ActivityID, "2026-12-07")
	assertSchedule(forward, target.ID, intake, "2026-12-07")
	assertSchedule(forward, target.ID, build, "2026-12-09")
	assertSchedule(forward, target.ID, ship, "2026-12-10")
	reversedOrder := input
	reversedOrder.Plans = []store.CrossProjectPlanReference{input.Plans[1], input.Plans[0]}
	if preview(admin, reversedOrder).PreviewHash != forward.PreviewHash {
		t.Fatal("reordering the same plan references changed the preview")
	}
	backward := input
	backward.AnchorDate, backward.Direction = "2026-12-11", "backward"
	plannedBack := preview(admin, backward)
	assertSchedule(plannedBack, source.ID, sourceTask.ActivityID, "2026-12-08")
	assertSchedule(plannedBack, target.ID, build, "2026-12-10")
	assertSchedule(plannedBack, target.ID, ship, "2026-12-11")
	title := "上游更新"
	upstream, err = updateRecordForTest(repo, ctx, admin, source.ID, upstream.ID, store.UpdateRecordInput{
		Revision: upstream.Revision, Title: &title,
	})
	must(t, err)
	_, err = apply(admin, input, forward.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_preview")
	forward = preview(admin, input)
	for _, plan := range forward.Plans {
		for _, item := range plan.Items {
			if item.Current != nil {
				t.Fatal("preview or stale apply wrote dates")
			}
		}
	}

	credential := installLinkTestApplication(t, repo, admin, source, "联合排期应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, app, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, "editor")
	must(t, err)
	_, err = apply(app, input, forward.PreviewHash)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	// The ordered last project fails after the earlier project's writes.
	lastProject := max(source.ID, target.ID)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE event_outbox ADD CONSTRAINT reject_cross_plan_late_event
		CHECK (project_id <> '%s' OR event_type NOT IN ('work_item.schedule_changed','work_item.plan_updated'))`, lastProject))
	must(t, err)
	if _, err := apply(admin, input, forward.PreviewHash); err == nil {
		t.Fatal("expected the second project's outbox write to fail")
	}
	afterFailure := preview(admin, input)
	if afterFailure.PreviewHash != forward.PreviewHash {
		t.Fatal("later project's failure did not roll back both plans")
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id IN ($2,$3)
		AND event_type IN ('work_item.schedule_changed','work_item.plan_updated')`, admin.TenantID, source.ID, target.ID).Scan(&events))
	if events != 0 {
		t.Fatalf("failed apply left %d scheduling events", events)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_cross_plan_late_event`)
	must(t, err)
	applied, err := apply(admin, reversedOrder, forward.PreviewHash)
	must(t, err)
	if len(applied.Plans) != 2 || applied.ChangedCount < 2 {
		t.Fatalf("expected both plans to commit: %+v", applied)
	}
	current, err := readWorkItemRecord(repo, ctx, admin, source.ID, upstream.ID)
	must(t, err)
	if current.Schedule == nil || current.Schedule.StartDate != "2026-12-07" || current.Schedule.DueDate != "2026-12-08" {
		t.Fatalf("source task schedule was not committed: %+v", current.Schedule)
	}
	fixed := input
	fixed.Durations, fixed.Fixed = nil, []store.CrossProjectPlanEndpoint{sourceTask}
	reviewed := preview(admin, fixed)
	assertSchedule(reviewed, target.ID, build, "2026-12-09")
	for _, plan := range reviewed.Plans {
		for _, item := range plan.Items {
			if item.Changed || (plan.ProjectID == source.ID && !item.Fixed) {
				t.Fatalf("stored plan differs from the reviewed result: %+v", item)
			}
		}
	}
	settled, err := apply(admin, fixed, reviewed.PreviewHash)
	must(t, err)
	if settled.ChangedCount != 0 {
		t.Fatalf("reapplying the existing schedule should be a no-op: %+v", settled)
	}
	beforeCalendarChange := preview(admin, input)
	calendar, err := store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}},
	})
	must(t, err)
	_, err = apply(admin, input, beforeCalendarChange.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_preview")
	afterCalendarChange := preview(admin, input)
	if afterCalendarChange.CalendarRevision != calendar.Revision {
		t.Fatalf("expected shared calendar revision %d, got %d", calendar.Revision, afterCalendarChange.CalendarRevision)
	}
	assertSchedule(afterCalendarChange, target.ID, build, "2026-12-10")

	updateEdge(store.UpdateCrossProjectPlanDependencyInput{
		TargetID: build, Revision: planActivityRevisionFixture(t, repo, admin, target.ID, downstream.ID, build), Predecessor: peer(third, another), Kind: "finish_to_start", ScheduleLinked: &linked,
	})
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, admin, input)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	input.Plans = append(input.Plans, store.CrossProjectPlanReference{ProjectID: third.ID, RecordID: another.ID})
	if result := preview(admin, input); len(result.Plans) != 3 {
		t.Fatalf("complete linked scope should contain three plans: %+v", result)
	}

	parent := create(third, "date-task", "本地依赖的共同上级")
	branch, err := createRecordForTest(repo, ctx, admin, third.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "含流程节点的计划", OwnerID: parent.ID,
	}, "")
	must(t, err)
	sibling, err := createRecordForTest(repo, ctx, admin, third.ID, store.CreateRecordInput{
		TypeID: "date-task", Title: "关联的兄弟计划", OwnerID: parent.ID,
	}, "")
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, third.ID, parent.ID, sibling.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, third.ID, parent.ID, "record:"+sibling.ID), Set: []store.TaskDependency{{PredecessorID: branch.ID, Kind: "finish_to_start"}},
	})
	must(t, err)
	external := create(source, "date-task", "另一个跨项目输入")
	branchBuild := "node:" + branch.ID + ":build"
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, third.ID, branch.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: branchBuild, Revision: planActivityRevisionFixture(t, repo, admin, third.ID, branch.ID, branchBuild), Predecessor: peer(source, external), Kind: "finish_to_start", ScheduleLinked: &linked,
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, third.ID, sibling.ID, localInput)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	siblingPlans := store.CrossProjectPlanScheduleInput{
		Plans: []store.CrossProjectPlanReference{
			{ProjectID: source.ID, RecordID: external.ID}, {ProjectID: third.ID, RecordID: branch.ID},
		},
		AnchorDate: input.AnchorDate, Direction: input.Direction,
	}
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, admin, siblingPlans)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	siblingPlans.Plans = append(siblingPlans.Plans, store.CrossProjectPlanReference{ProjectID: third.ID, RecordID: sibling.ID})
	siblingPreview := preview(admin, siblingPlans)
	assertSchedule(siblingPreview, third.ID, branchBuild, "2026-12-09")
	assertSchedule(siblingPreview, third.ID, "record:"+sibling.ID, "2026-12-11")
	_, err = apply(admin, siblingPlans, siblingPreview.PreviewHash)
	must(t, err)
	// Both the sibling root and its child are reachable via cross-root native edges.
	// Discovery must add the covering sibling root without depending on record ID order.
	siblingChild, err := createRecordForTest(repo, ctx, admin, third.ID, store.CreateRecordInput{
		TypeID: "date-task", Title: "兄弟计划里的任务", OwnerID: sibling.ID,
	}, "")
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, third.ID, parent.ID, siblingChild.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, third.ID, parent.ID, "record:"+siblingChild.ID), Set: []store.TaskDependency{{PredecessorID: branch.ID, Kind: "finish_to_start"}},
	})
	must(t, err)
	assertDiscoveredSiblingScope := func() {
		t.Helper()
		for _, seed := range siblingPlans.Plans {
			scope, err := store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, admin, seed.ProjectID, seed.RecordID)
			must(t, err)
			if scope.Mode != "joint" || len(scope.Plans) != 3 {
				t.Fatalf("same-project sibling dependency did not expand from seed %+v: %+v", seed, scope)
			}
			found := make(map[store.CrossProjectPlanReference]bool, len(scope.Plans))
			for _, plan := range scope.Plans {
				found[plan.CrossProjectPlanReference] = true
			}
			for _, expected := range siblingPlans.Plans {
				if !found[expected] {
					t.Fatalf("scope from %+v omitted the disjoint plan %+v: %+v", seed, expected, scope)
				}
			}
		}
	}
	assertDiscoveredSiblingScope()

	// A child can be the first native activity reached, with its plan root
	// only discoverable through a later native dependency in that branch.
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, third.ID, parent.ID, sibling.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, third.ID, parent.ID, "record:"+sibling.ID), Remove: []string{branch.ID},
		Set: []store.TaskDependency{{PredecessorID: siblingChild.ID, Kind: "finish_to_start"}},
	})
	must(t, err)
	siblingPreview = preview(admin, siblingPlans)
	if len(siblingPreview.Plans) != 3 {
		t.Fatal("explicit scope unexpectedly rejected the transitive native dependency")
	}
	assertDiscoveredSiblingScope()
}
