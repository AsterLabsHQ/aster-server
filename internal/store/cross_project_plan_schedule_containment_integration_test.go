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

func TestCrossProjectPlanScheduleChangeContainmentOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目节点日期联动")
	must(t, err)
	config := nodeFlowConfiguration()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:1], nil
	flow.Nodes[0].Restricted = true
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "plan", Key: "plan", Name: "协作计划"},
		store.ProjectWorkItemType{ID: "step", Key: "step", Name: "工序", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project := func(name string) store.Project {
		t.Helper()
		result, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), result.ID, editor.MemberID, "editor")
		must(t, err)
		return result
	}
	left, right := project("执行"), project("发布")
	create := func(projectID string, input store.CreateRecordInput) store.Record {
		t.Helper()
		result, err := createRecordForTest(repo, ctx, admin, projectID, input, "")
		must(t, err)
		return result
	}
	owner := create(left.ID, store.CreateRecordInput{Title: "执行计划", TypeID: "delivery", RoleAssignments: map[string][]string{"lead": {admin.MemberID}}})
	publication := create(right.ID, store.CreateRecordInput{Title: "发布计划", TypeID: "plan"})
	task := func(projectID, rootID, nodeID, title, start, due string) store.Record {
		return create(projectID, store.CreateRecordInput{Title: title, TypeID: "step", OwnerID: rootID, OwnerNodeID: nodeID,
			Schedule: &store.Schedule{StartDate: start, DueDate: due}})
	}
	start := task(right.ID, publication.ID, "", "前置通知", "2026-12-07", "2026-12-07")
	successor := task(right.ID, publication.ID, "", "发布公告", "2026-12-10", "2026-12-10")
	child := task(left.ID, owner.ID, "intake", "实施改动", "2026-12-09", "2026-12-09")
	sibling := task(left.ID, owner.ID, "intake", "确认范围", "2026-12-08", "2026-12-08")
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, left.ID, owner.ID, store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, left.ID, owner.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, left.ID, owner.ID),
		RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake",
			Schedule: store.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}}}}})
	must(t, err)
	endpoint := func(projectID, rootID, id string) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: projectID, RootRecordID: rootID, ActivityID: id}
	}
	node := endpoint(left.ID, owner.ID, "node:"+owner.ID+":intake")
	origin, kept := endpoint(left.ID, owner.ID, "record:"+child.ID), endpoint(left.ID, owner.ID, "record:"+sibling.ID)
	predecessor, next := endpoint(right.ID, publication.ID, "record:"+start.ID), endpoint(right.ID, publication.ID, "record:"+successor.ID)
	link := func(from, to store.CrossProjectPlanEndpoint, revision int64) {
		t.Helper()
		linked := true
		_, err := store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, to.ProjectID, to.RootRecordID, store.UpdateCrossProjectPlanDependencyInput{
			TargetID: to.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, to.ProjectID, to.RootRecordID, to.ActivityID), Predecessor: from, Kind: "finish_to_start", ScheduleLinked: &linked,
		})
		must(t, err)
	}
	// All three activities in the envelope participate exclusively through cross-project links.
	link(predecessor, origin, child.Revision)
	link(predecessor, kept, sibling.Revision)
	link(node, next, successor.Revision)
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-14", Working: false}}})
	must(t, err)
	read := func(e store.CrossProjectPlanEndpoint) store.RecordPlanRow {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, e.ProjectID, e.RootRecordID)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.ID == e.ActivityID })
		if index < 0 {
			t.Fatalf("plan omitted activity %+v", e)
		}
		return plan.Rows[index]
	}
	before := []store.RecordPlanRow{read(origin), read(kept), read(node), read(next), read(predecessor)}
	zero := 0
	requested := planningkit.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11", EstimateMinutes: &zero}
	input := store.CrossProjectPlanScheduleInput{Direction: "forward", Plans: []store.CrossProjectPlanReference{
		{ProjectID: left.ID, RecordID: owner.ID}, {ProjectID: right.ID, RecordID: publication.ID}},
		Change: &store.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: origin, Schedule: &requested,
			ExpectedRecordRevision: &before[0].RecordRevision, Keep: []store.CrossProjectPlanEndpoint{kept}}}
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, editor, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	preview, err := store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, admin, input)
	must(t, err)
	items := make(map[string]store.CrossProjectPlanScheduleItem)
	for _, plan := range preview.Plans {
		for _, item := range plan.Items {
			items[item.RowID] = item
		}
	}
	parentItem, successorItem := items[node.ActivityID], items[next.ActivityID]
	if len(items) != 4 || !reflect.DeepEqual(items[origin.ActivityID].Schedule, requested) || !items[kept.ActivityID].Fixed ||
		items[kept.ActivityID].Changed || parentItem.Schedule.StartDate != "2026-12-08" || parentItem.Schedule.DueDate != "2026-12-11" ||
		parentItem.Reason != "node_task_containment" || successorItem.Schedule.StartDate != "2026-12-15" ||
		!slices.Contains(successorItem.RelatedActivities, node) || !reflect.DeepEqual(read(origin), before[0]) {
		t.Fatalf("unexpected cross-project containment preview: %+v", preview)
	}
	applied, err := store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, admin, store.ApplyCrossProjectPlanScheduleInput{CrossProjectPlanScheduleInput: input, PreviewHash: preview.PreviewHash})
	must(t, err)
	if applied.ChangedCount != 3 || applied.ApplicationID == "" || !reflect.DeepEqual(read(origin).Schedule, &requested) ||
		!reflect.DeepEqual(read(node).Schedule, &parentItem.Schedule) || !reflect.DeepEqual(read(next).Schedule, &successorItem.Schedule) ||
		!reflect.DeepEqual(read(kept).Schedule, before[1].Schedule) || !reflect.DeepEqual(read(predecessor).Schedule, before[4].Schedule) {
		t.Fatalf("application diverged from preview: %+v", applied)
	}
	restored, err := store.PlanningForTest(repo).UndoCrossProjectPlanSchedule(ctx, admin, applied.ApplicationID)
	must(t, err)
	replay, err := store.PlanningForTest(repo).UndoCrossProjectPlanSchedule(ctx, admin, applied.ApplicationID)
	must(t, err)
	if restored.ChangedCount != 3 || !reflect.DeepEqual(restored, replay) {
		t.Fatalf("unexpected undo receipt: %+v, %+v", restored, replay)
	}
	for index, e := range []store.CrossProjectPlanEndpoint{origin, kept, node, next, predecessor} {
		if got := read(e).Schedule; !reflect.DeepEqual(got, before[index].Schedule) {
			t.Fatalf("undo left wrong dates for %+v: %+v", e, got)
		}
	}
}
