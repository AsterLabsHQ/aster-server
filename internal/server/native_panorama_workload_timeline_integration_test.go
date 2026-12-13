package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadTimelineOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "时间轴团队排期授权", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "人员排期时间轴")
	must(t, err)
	for _, actor := range []testworld.Actor{first, second, viewer} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	config := projectfixture.NodeFlowDefinition()
	config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	teamPolicy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types[0].ActionPolicy = teamPolicy
	config.Fields = append(config.Fields,
		configmodel.ProjectField{ID: "dates", Key: "dates", Name: "排期区间", Kind: "date_range"},
		configmodel.ProjectField{ID: "minutes", Key: "minutes", Name: "预计分钟", Kind: "number"})
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "时间轴任务", IsTask: true, ActionPolicy: teamPolicy},
		configmodel.ProjectWorkItemType{ID: "timeline-work", Key: "timeline-work", Name: "状态流程排期", ActionPolicy: teamPolicy, RoleIDs: []string{"lead"},
			FieldBindings:   []configmodel.ProjectFieldBinding{{FieldID: "dates"}, {FieldID: "minutes"}},
			OverallSchedule: &configmodel.WorkItemOverallSchedule{DateRangeFieldID: "dates", EstimateFieldID: "minutes", RoleIDs: []string{"lead"}}})
	nestedFlow := config.Workflows[0]
	nestedFlow.ID, nestedFlow.Key, nestedFlow.Name = "task-node-flow", "task-node-flow", "任务内部节点流程"
	nestedGraph := *nestedFlow.NodeFlow
	nestedGraph.Nodes = slices.Clone(nestedGraph.Nodes)
	for i := range nestedGraph.Nodes {
		nestedGraph.Nodes[i].FormID = ""
	}
	nestedFlow.NodeFlow = &nestedGraph
	config.Workflows = append(config.Workflows, nestedFlow)
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "timeline-nested", Key: "timeline-nested", Name: "有内部节点的任务",
		IsTask: true, ActionPolicy: teamPolicy, RoleIDs: []string{"lead", "developer", "qa"},
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "extended"}}, WorkflowIDs: []string{nestedFlow.ID}, DefaultWorkflowID: nestedFlow.ID})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "同屏排期", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	for _, actor := range []testworld.Actor{first, second} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	team, err := repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, planningfixture.CreatePlanningTeamInput{
		Name: "第一排期组", Visibility: "spaces", MemberIDs: []string{first.MemberID}, DepartmentIDs: []string{}, SpaceIDs: []string{space.ID},
	})
	must(t, err)
	const monday, tuesday, wednesday, thursday, friday = "2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10", "2026-12-11"
	min := func(value int) *int { return &value }
	newParent := func(title string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: title, RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {first.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	setPlan := func(parent workitemmodel.Record, schedules ...planningmodel.RecordPlanNodeSchedule) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, planningbiz.UpdateRecordPlanInput{
			RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: schedules},
		})
		must(t, err)
	}
	createTask := func(parent workitemmodel.Record, nodeID, title, memberID string, value planningmodel.Schedule) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "timeline-task", Title: title, OwnerID: parent.ID, OwnerNodeID: nodeID, AssigneeIDs: []string{memberID}, Schedule: (*workitemmodel.Schedule)(&value),
		}, "")
		must(t, err)
		return task
	}
	parent := newParent("节点与任务")
	setPlan(parent,
		planningmodel.RecordPlanNodeSchedule{NodeID: "intake", Schedule: planningmodel.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: min(200)}},
		planningmodel.RecordPlanNodeSchedule{NodeID: "build", Schedule: planningmodel.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: min(999)}})
	createTask(parent, "intake", "只在周二分摊的节点任务", first.MemberID, planningmodel.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: min(80)})
	createTask(parent, "intake", "只有周一截止日期的节点任务", first.MemberID, planningmodel.Schedule{DueDate: monday, EstimateMinutes: min(20)})
	ordinary := createTask(parent, "", "周三至周四的普通任务", first.MemberID, planningmodel.Schedule{StartDate: wednesday, DueDate: thursday, EstimateMinutes: min(40)})
	datesOnly := createTask(parent, "", "有日期但无估算", first.MemberID, planningmodel.Schedule{StartDate: wednesday, DueDate: wednesday})
	amountOnly := createTask(parent, "", "有估算但无排期", first.MemberID, planningmodel.Schedule{EstimateMinutes: min(17)})
	createTask(parent, "", "其他成员的计划", second.MemberID, planningmodel.Schedule{StartDate: wednesday, DueDate: wednesday, EstimateMinutes: min(700)})
	gapped := newParent("周中没有有效组件")
	setPlan(gapped, planningmodel.RecordPlanNodeSchedule{NodeID: "intake", Schedule: planningmodel.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: min(60)}})
	createTask(gapped, "intake", "周一的工作", first.MemberID, planningmodel.Schedule{StartDate: monday, DueDate: monday, EstimateMinutes: min(30)})
	createTask(gapped, "intake", "周五的工作", first.MemberID, planningmodel.Schedule{StartDate: friday, DueDate: friday, EstimateMinutes: min(30)})
	status, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "timeline-work", Title: "状态流整体排期", RoleAssignments: map[string][]string{"lead": {first.MemberID}},
		Values: map[string]json.RawMessage{"dates": json.RawMessage(`{"startDate":"2026-12-07","endDate":"2026-12-09"}`), "minutes": json.RawMessage(`75`)},
	}, "")
	must(t, err)
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{Name: "团队在同一时间轴", Visibility: "shared", SpaceID: space.ID,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}, {ProjectID: project.ID, TypeID: "timeline-work"}},
	})
	must(t, err)
	input := panoramafixture.WorkloadTimelineInput{Scope: "team", TeamIDs: []string{team.ID}, IncludeDirectSubtasks: true,
		DateRange: panoramafixture.MetricDateRange{StartDate: tuesday, EndDate: wednesday}, Limit: 2}
	page, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, input)
	must(t, err)
	if len(page.ViewRevision) != 64 || page.DateRange != input.DateRange || len(page.Items) != 2 || page.NextCursor == "" || len(page.Days) != 2 {
		t.Fatalf("timeline did not preserve range or pagination: %+v", page)
	}
	if page.Days[0].Date != tuesday || !page.Days[0].Working || page.Days[1].Date != wednesday || !page.Days[1].Working {
		t.Fatalf("incorrect calendar days: %+v", page.Days)
	}
	if len(page.Members) != 1 || page.Members[0].MemberID != first.MemberID || page.Members[0].Name == "" ||
		page.Members[0].ScheduledCount != 3 || page.Members[0].IncompleteCount != 0 || page.Members[0].AllocatedMinutes == nil || *page.Members[0].AllocatedMinutes != "190" {
		t.Fatalf("page summary did not include the full selected member window: %+v", page.Members)
	}
	next := input
	next.Cursor = page.NextCursor
	secondPage, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, next)
	must(t, err)
	if len(secondPage.Items) != 1 || secondPage.NextCursor != "" {
		t.Fatalf("timeline duplicated or lost an item between pages: %+v", secondPage)
	}
	seen := make(map[string]bool)
	for _, row := range append(page.Items, secondPage.Items...) {
		if row.ProjectID != project.ID || row.MemberID != first.MemberID || row.ScheduleStatus != "scheduled" || row.AllocatedMinutes == nil || seen[row.Kind] {
			t.Fatalf("timeline projected an unexpected work scope: %+v", row)
		}
		seen[row.Kind] = true
		switch row.Kind {
		case "node":
			if row.RecordID != parent.ID || row.NodeID != "intake" || *row.AllocatedMinutes != "120" || len(row.Segments) != 2 {
				t.Fatalf("timeline lost the node and task allocations: %+v", row)
			}
		case "subtask":
			if row.RecordID != ordinary.ID || row.ParentRecordID != parent.ID || *row.AllocatedMinutes != "20" || len(row.Segments) != 1 ||
				row.Segments[0].DueDate != thursday || row.Segments[0].DisplayDueDate != wednesday {
				t.Fatalf("task segment did not clip to the timeline window: %+v", row)
			}
		case "work_item":
			if row.RecordID != status.ID || *row.AllocatedMinutes != "50" {
				t.Fatalf("incorrect status-flow timeline allocation: %+v", row)
			}
		default:
			t.Fatalf("unexpected timeline item kind: %+v", row)
		}
	}
	incomplete := input
	incomplete.IncludeUnscheduled, incomplete.Limit = true, 10
	all, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, incomplete)
	must(t, err)
	if len(all.Items) != 5 || len(all.Members) != 1 || all.Members[0].IncompleteCount != 2 {
		t.Fatalf("incomplete plans or gap filtering are wrong: %+v", all)
	}
	for _, row := range all.Items {
		if row.RecordID == datesOnly.ID || row.RecordID == amountOnly.ID {
			if row.ScheduleStatus != "incomplete" || row.AllocatedMinutes != nil {
				t.Fatalf("incomplete plan claimed window time: %+v", row)
			}
		}
	}
	weekend := input
	weekend.DateRange = panoramafixture.MetricDateRange{StartDate: friday, EndDate: "2026-12-12"}
	endOfWeek, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, weekend)
	must(t, err)
	if len(endOfWeek.Days) != 2 || !endOfWeek.Days[0].Working || endOfWeek.Days[1].Working || !slices.ContainsFunc(endOfWeek.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.RecordID == gapped.ID && item.AllocatedMinutes != nil && *item.AllocatedMinutes == "30"
	}) {
		t.Fatalf("weekend grid or scheduled portion was not preserved: %+v", endOfWeek)
	}
	memberOverride := input
	memberOverride.MemberIDs = []string{second.MemberID}
	denied, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, memberOverride)
	must(t, err)
	if len(denied.Items) != 0 || len(denied.Members) != 0 {
		t.Fatalf("member selector widened the selected team: %+v", denied)
	}
	wrongScope := input
	wrongScope.Cursor, wrongScope.IncludeUnscheduled = page.NextCursor, true
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, wrongScope)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, ordinary.ID, workitemtx.UpdateRecordTxInput{Revision: ordinary.Revision,
		Schedule: &workitemmodel.Schedule{StartDate: wednesday, DueDate: thursday, EstimateMinutes: min(44)},
	})
	must(t, err)
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, next)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	beforeCalendar, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, input)
	must(t, err)
	if beforeCalendar.NextCursor == "" {
		t.Fatal("test needs a cursor issued before the calendar change")
	}
	calendar, err := repo.Planning.TenantWorkCalendar(ctx, identityTestSubject(t, admin))
	must(t, err)
	calendar.Rules = append(calendar.Rules, planningfixture.WorkCalendarRule{Date: wednesday, Working: false})
	calendar, err = repo.Planning.UpdateTenantWorkCalendar(ctx, identityTestSubject(t, admin), admin.RequestID, calendar)
	must(t, err)
	updated, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, input)
	must(t, err)
	if updated.CalendarRevision != calendar.Revision || len(updated.Days) != 2 || updated.Days[1].Working || len(updated.Members) != 1 ||
		updated.Members[0].AllocatedMinutes == nil || *updated.Members[0].AllocatedMinutes != "142.5" {
		t.Fatalf("new work calendar was not used for bars or minutes: %+v", updated)
	}
	next.Cursor = beforeCalendar.NextCursor
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, next)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	personal := input
	personal.Scope, personal.TeamIDs, personal.Limit = "", nil, 10
	mine, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, first), view.ID, personal)
	must(t, err)
	if len(mine.Members) != 1 || mine.Members[0].MemberID != first.MemberID || !slices.ContainsFunc(mine.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.Kind == "node" && item.NodeID == "build"
	}) {
		t.Fatalf("personal mode lost the responsible member's node permissions: %+v", mine)
	}
	nested := func(owner workitemmodel.Record, nodeID string) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "timeline-nested", Title: "拥有自己节点的任务", OwnerID: owner.ID, OwnerNodeID: nodeID,
			RoleAssignments: map[string][]string{"lead": {first.MemberID}}, AssigneeIDs: []string{first.MemberID},
			Schedule: &workitemmodel.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: min(800)},
		}, "")
		must(t, err)
		setPlan(task, planningmodel.RecordPlanNodeSchedule{NodeID: "intake", Schedule: planningmodel.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: min(50)}})
		return task
	}
	selectedTask := nested(parent, "")
	outer := newParent("外层节点容器")
	nested(outer, "intake")
	nestedView, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "直接选中有节点的任务", Visibility: "shared", SpaceID: space.ID,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "timeline-nested"}},
	})
	must(t, err)
	nestedOnly, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), nestedView.ID, input)
	must(t, err)
	if len(nestedOnly.Items) != 1 || nestedOnly.Items[0].RecordID != selectedTask.ID || nestedOnly.Items[0].Kind != "node" ||
		nestedOnly.Items[0].AllocatedMinutes == nil || *nestedOnly.Items[0].AllocatedMinutes != "50" {
		t.Fatalf("direct nested workflow was double-counted or included an outer-bound task's own nodes: %+v", nestedOnly)
	}
	expandedView := input
	expandedView.Search, expandedView.Limit = parent.Title, 10
	expandedOnly, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, expandedView)
	must(t, err)
	if !slices.ContainsFunc(expandedOnly.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.RecordID == selectedTask.ID && item.Kind == "subtask" && item.ParentRecordID == parent.ID &&
			item.AllocatedMinutes != nil && *item.AllocatedMinutes == "800"
	}) {
		t.Fatalf("an expanded-only task lost its native schedule: %+v", expandedOnly)
	}
	combinedView, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "任务来源与父项展开", Visibility: "shared", SpaceID: space.ID,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}, {ProjectID: project.ID, TypeID: "timeline-nested"}},
	})
	must(t, err)
	for _, scenario := range []struct{ nodeID, kind, minutes string }{
		{nodeID: "intake", kind: "node", minutes: "50"},
		{nodeID: "no-matching-node", kind: "subtask", minutes: "800"},
	} {
		filtered := input
		filtered.Limit = 100
		filtered.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: project.ID, TypeID: "timeline-nested", NodeIDs: []string{scenario.nodeID}}}
		result, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), combinedView.ID, filtered)
		must(t, err)
		matches := slices.DeleteFunc(slices.Clone(result.Items), func(item panoramafixture.WorkloadTimelineItem) bool {
			return item.RecordID != selectedTask.ID
		})
		if len(matches) != 1 || matches[0].Kind != scenario.kind || matches[0].AllocatedMinutes == nil || *matches[0].AllocatedMinutes != scenario.minutes {
			t.Fatalf("filtered task source suppressed or double-counted unrestricted parent expansion for %s: %+v", scenario.nodeID, matches)
		}
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	empty, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, input)
	must(t, err)
	if len(empty.Items) != 0 || len(empty.Members) != 0 {
		t.Fatalf("timeline retained member details after team workload was revoked: %+v", empty)
	}
}
