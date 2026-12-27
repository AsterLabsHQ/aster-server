package planning_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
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

func TestCrossProjectPlanScheduleChangeContainmentOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "跨项目节点日期联动")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:1], nil
	flow.Nodes[0].Restricted = true
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "plan", Key: "plan", Name: "协作计划"},
		configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "工序", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project := func(name string) definitionmodel.Project {
		t.Helper()
		result, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), result.ID, editor.MemberID, "editor")
		must(t, err)
		return result
	}
	left, right := project("执行"), project("发布")
	create := func(projectID string, input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		result, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectID, input, "")
		must(t, err)
		return result
	}
	owner := create(left.ID, workitemmodel.CreateWorkItemInput{Title: "执行计划", TypeID: "delivery", RoleAssignments: map[string][]string{"lead": {admin.MemberID}}})
	publication := create(right.ID, workitemmodel.CreateWorkItemInput{Title: "发布计划", TypeID: "plan"})
	task := func(projectID, rootID, nodeID, title, start, due string) workitemmodel.Record {
		return create(projectID, workitemmodel.CreateWorkItemInput{Title: title, TypeID: "step", OwnerID: rootID, OwnerNodeID: nodeID,
			Schedule: &workitemmodel.Schedule{StartDate: start, DueDate: due}})
	}
	start := task(right.ID, publication.ID, "", "前置通知", "2026-12-07", "2026-12-07")
	successor := task(right.ID, publication.ID, "", "发布公告", "2026-12-10", "2026-12-10")
	child := task(left.ID, owner.ID, "intake", "实施改动", "2026-12-09", "2026-12-09")
	sibling := task(left.ID, owner.ID, "intake", "确认范围", "2026-12-08", "2026-12-08")
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), left.ID, owner.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, left.ID, owner.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, left.ID, owner.ID),
		RecordPlanSettings: planningbiz.RecordPlanSettings{NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake",
			Schedule: planningbiz.Schedule{StartDate: "2026-12-08", DueDate: "2026-12-09"}}}}})
	must(t, err)
	endpoint := func(projectID, rootID, id string) planning.CrossProjectPlanEndpoint {
		return planning.CrossProjectPlanEndpoint{ProjectID: projectID, RootRecordID: rootID, ActivityID: id}
	}
	node := endpoint(left.ID, owner.ID, "node:"+owner.ID+":intake")
	origin, kept := endpoint(left.ID, owner.ID, "record:"+child.ID), endpoint(left.ID, owner.ID, "record:"+sibling.ID)
	predecessor, next := endpoint(right.ID, publication.ID, "record:"+start.ID), endpoint(right.ID, publication.ID, "record:"+successor.ID)
	link := func(from, to planning.CrossProjectPlanEndpoint, revision int64) {
		t.Helper()
		linked := true
		_, err := repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), to.ProjectID, to.RootRecordID, planningbiz.UpdateCrossProjectPlanDependencyInput{
			TargetID: to.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, to.ProjectID, to.RootRecordID, to.ActivityID), Predecessor: from, Kind: "finish_to_start", ScheduleLinked: &linked,
		})
		must(t, err)
	}
	// All three activities in the envelope participate exclusively through cross-project links.
	link(predecessor, origin, child.Revision)
	link(predecessor, kept, sibling.Revision)
	link(node, next, successor.Revision)
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-14", Working: false}}})
	must(t, err)
	read := func(e planning.CrossProjectPlanEndpoint) planningbiz.RecordPlanRow {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), e.ProjectID, e.RootRecordID)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == e.ActivityID })
		if index < 0 {
			t.Fatalf("plan omitted activity %+v", e)
		}
		return plan.Rows[index]
	}
	before := []planningbiz.RecordPlanRow{read(origin), read(kept), read(node), read(next), read(predecessor)}
	zero := 0
	scope, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(admin), left.ID, owner.ID)
	must(t, err)
	requested := planningmodel.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11", EstimateMinutes: &zero}
	input := planningbiz.CrossProjectPlanScheduleInput{Direction: "forward", Plans: []planning.CrossProjectPlanReference{
		{ProjectID: left.ID, RecordID: owner.ID}, {ProjectID: right.ID, RecordID: publication.ID}},
		Change: &planning.CrossProjectPlanScheduleChange{CrossProjectPlanEndpoint: origin, Schedule: &requested,
			ExpectedScheduleRevision: before[0].ScheduleRevision, ExpectedScopeRevision: scope.ScopeRevision, Keep: []planning.CrossProjectPlanEndpoint{kept}}}
	_, err = repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(editor), input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	preview, err := repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(admin), input)
	must(t, err)
	items := make(map[string]planning.CrossProjectPlanScheduleItem)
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
	applied, err := repo.PlanSchedule.ApplyCrossProjectPlanSchedule(ctx, planningActor(admin), planningbiz.ApplyCrossProjectPlanScheduleInput{CrossProjectPlanScheduleInput: input, PreviewHash: preview.PreviewHash})
	must(t, err)
	if applied.ChangedCount != 3 || applied.ApplicationID == "" || !reflect.DeepEqual(read(origin).Schedule, &requested) ||
		!reflect.DeepEqual(read(node).Schedule, &parentItem.Schedule) || !reflect.DeepEqual(read(next).Schedule, &successorItem.Schedule) ||
		!reflect.DeepEqual(read(kept).Schedule, before[1].Schedule) || !reflect.DeepEqual(read(predecessor).Schedule, before[4].Schedule) {
		t.Fatalf("application diverged from preview: %+v", applied)
	}
	restored, err := repo.Planning.UndoCrossProjectPlanSchedule(ctx, planningActor(admin), applied.ApplicationID)
	must(t, err)
	replay, err := repo.Planning.UndoCrossProjectPlanSchedule(ctx, planningActor(admin), applied.ApplicationID)
	must(t, err)
	if restored.ChangedCount != 3 || !reflect.DeepEqual(restored, replay) {
		t.Fatalf("unexpected undo receipt: %+v, %+v", restored, replay)
	}
	for index, e := range []planning.CrossProjectPlanEndpoint{origin, kept, node, next, predecessor} {
		if got := read(e).Schedule; !reflect.DeepEqual(got, before[index].Schedule) {
			t.Fatalf("undo left wrong dates for %+v: %+v", e, got)
		}
	}
}
