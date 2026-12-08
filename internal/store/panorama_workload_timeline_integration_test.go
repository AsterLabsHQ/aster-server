package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestPanoramaWorkloadTimelineOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	first := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	second := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "时间轴团队排期授权", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "人员排期时间轴")
	must(t, err)
	for _, actor := range []store.Principal{first, second, viewer} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	config := nodeFlowConfiguration()
	config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = store.NodeScheduleModeDynamic
	config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	teamPolicy := &store.WorkItemActionPolicy{TeamWorkload: &store.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types[0].ActionPolicy = teamPolicy
	config.Fields = append(config.Fields,
		store.ProjectField{ID: "dates", Key: "dates", Name: "排期区间", Kind: "date_range"},
		store.ProjectField{ID: "minutes", Key: "minutes", Name: "预计分钟", Kind: "number"})
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "时间轴任务", IsTask: true, ActionPolicy: teamPolicy},
		store.ProjectWorkItemType{ID: "timeline-work", Key: "timeline-work", Name: "状态流程排期", ActionPolicy: teamPolicy, RoleIDs: []string{"lead"},
			FieldBindings:   []store.ProjectFieldBinding{{FieldID: "dates"}, {FieldID: "minutes"}},
			OverallSchedule: &store.WorkItemOverallSchedule{DateRangeFieldID: "dates", EstimateFieldID: "minutes", RoleIDs: []string{"lead"}}})
	nestedFlow := config.Workflows[0]
	nestedFlow.ID, nestedFlow.Key, nestedFlow.Name = "task-node-flow", "task-node-flow", "任务内部节点流程"
	nestedGraph := *nestedFlow.NodeFlow
	nestedGraph.Nodes = slices.Clone(nestedGraph.Nodes)
	for i := range nestedGraph.Nodes {
		nestedGraph.Nodes[i].FormID = ""
	}
	nestedFlow.NodeFlow = &nestedGraph
	config.Workflows = append(config.Workflows, nestedFlow)
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "timeline-nested", Key: "timeline-nested", Name: "有内部节点的任务",
		IsTask: true, ActionPolicy: teamPolicy, RoleIDs: []string{"lead", "developer", "qa"},
		FieldBindings: []store.ProjectFieldBinding{{FieldID: "extended"}}, WorkflowIDs: []string{nestedFlow.ID}, DefaultWorkflowID: nestedFlow.ID})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "同屏排期", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	for _, actor := range []store.Principal{first, second} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	team, err := store.PlanningForTest(repo).CreatePlanningTeam(ctx, admin, planningfixture.CreatePlanningTeamInput{
		Name: "第一排期组", Visibility: "spaces", MemberIDs: []string{first.MemberID}, DepartmentIDs: []string{}, SpaceIDs: []string{space.ID},
	})
	must(t, err)
	const monday, tuesday, wednesday, thursday, friday = "2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10", "2026-12-11"
	min := func(value int) *int { return &value }
	newParent := func(title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "delivery", Title: title, RoleAssignments: map[string][]string{"lead": {first.MemberID}, "developer": {first.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	setPlan := func(parent store.Record, schedules ...store.RecordPlanNodeSchedule) {
		t.Helper()
		_, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, parent.ID, store.UpdateRecordPlanInput{
			RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, parent.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: schedules},
		})
		must(t, err)
	}
	createTask := func(parent store.Record, nodeID, title, memberID string, value store.Schedule) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "timeline-task", Title: title, OwnerID: parent.ID, OwnerNodeID: nodeID, AssigneeIDs: []string{memberID}, Schedule: &value,
		}, "")
		must(t, err)
		return task
	}
	parent := newParent("节点与任务")
	setPlan(parent,
		store.RecordPlanNodeSchedule{NodeID: "intake", Schedule: store.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: min(200)}},
		store.RecordPlanNodeSchedule{NodeID: "build", Schedule: store.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: min(999)}})
	createTask(parent, "intake", "只在周二分摊的节点任务", first.MemberID, store.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: min(80)})
	createTask(parent, "intake", "只有周一截止日期的节点任务", first.MemberID, store.Schedule{DueDate: monday, EstimateMinutes: min(20)})
	ordinary := createTask(parent, "", "周三至周四的普通任务", first.MemberID, store.Schedule{StartDate: wednesday, DueDate: thursday, EstimateMinutes: min(40)})
	datesOnly := createTask(parent, "", "有日期但无估算", first.MemberID, store.Schedule{StartDate: wednesday, DueDate: wednesday})
	amountOnly := createTask(parent, "", "有估算但无排期", first.MemberID, store.Schedule{EstimateMinutes: min(17)})
	createTask(parent, "", "其他成员的计划", second.MemberID, store.Schedule{StartDate: wednesday, DueDate: wednesday, EstimateMinutes: min(700)})
	gapped := newParent("周中没有有效组件")
	setPlan(gapped, store.RecordPlanNodeSchedule{NodeID: "intake", Schedule: store.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: min(60)}})
	createTask(gapped, "intake", "周一的工作", first.MemberID, store.Schedule{StartDate: monday, DueDate: monday, EstimateMinutes: min(30)})
	createTask(gapped, "intake", "周五的工作", first.MemberID, store.Schedule{StartDate: friday, DueDate: friday, EstimateMinutes: min(30)})
	status, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "timeline-work", Title: "状态流整体排期", RoleAssignments: map[string][]string{"lead": {first.MemberID}},
		Values: map[string]json.RawMessage{"dates": json.RawMessage(`{"startDate":"2026-12-07","endDate":"2026-12-09"}`), "minutes": json.RawMessage(`75`)},
	}, "")
	must(t, err)
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "团队在同一时间轴", Visibility: "shared", SpaceID: space.ID,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}, {ProjectID: project.ID, TypeID: "timeline-work"}},
	})
	must(t, err)
	input := panoramafixture.WorkloadTimelineInput{Scope: "team", TeamIDs: []string{team.ID}, IncludeDirectSubtasks: true,
		DateRange: panoramafixture.MetricDateRange{StartDate: tuesday, EndDate: wednesday}, Limit: 2}
	page, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, input)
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
	secondPage, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, next)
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
	all, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, incomplete)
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
	endOfWeek, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, weekend)
	must(t, err)
	if len(endOfWeek.Days) != 2 || !endOfWeek.Days[0].Working || endOfWeek.Days[1].Working || !slices.ContainsFunc(endOfWeek.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.RecordID == gapped.ID && item.AllocatedMinutes != nil && *item.AllocatedMinutes == "30"
	}) {
		t.Fatalf("weekend grid or scheduled portion was not preserved: %+v", endOfWeek)
	}
	memberOverride := input
	memberOverride.MemberIDs = []string{second.MemberID}
	denied, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, memberOverride)
	must(t, err)
	if len(denied.Items) != 0 || len(denied.Members) != 0 {
		t.Fatalf("member selector widened the selected team: %+v", denied)
	}
	wrongScope := input
	wrongScope.Cursor, wrongScope.IncludeUnscheduled = page.NextCursor, true
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, wrongScope)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, ordinary.ID, store.UpdateRecordInput{Revision: ordinary.Revision,
		Schedule: &store.Schedule{StartDate: wednesday, DueDate: thursday, EstimateMinutes: min(44)},
	})
	must(t, err)
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, next)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	beforeCalendar, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, input)
	must(t, err)
	if beforeCalendar.NextCursor == "" {
		t.Fatal("test needs a cursor issued before the calendar change")
	}
	calendar, err := store.PlanningForTest(repo).TenantWorkCalendar(ctx, admin)
	must(t, err)
	calendar.Rules = append(calendar.Rules, planningfixture.WorkCalendarRule{Date: wednesday, Working: false})
	calendar, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, calendar)
	must(t, err)
	updated, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, input)
	must(t, err)
	if updated.CalendarRevision != calendar.Revision || len(updated.Days) != 2 || updated.Days[1].Working || len(updated.Members) != 1 ||
		updated.Members[0].AllocatedMinutes == nil || *updated.Members[0].AllocatedMinutes != "142.5" {
		t.Fatalf("new work calendar was not used for bars or minutes: %+v", updated)
	}
	next.Cursor = beforeCalendar.NextCursor
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, next)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	personal := input
	personal.Scope, personal.TeamIDs, personal.Limit = "", nil, 10
	mine, err := queryPanoramaWorkloadTimeline(repo, ctx, first, view.ID, personal)
	must(t, err)
	if len(mine.Members) != 1 || mine.Members[0].MemberID != first.MemberID || !slices.ContainsFunc(mine.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.Kind == "node" && item.NodeID == "build"
	}) {
		t.Fatalf("personal mode lost the responsible member's node permissions: %+v", mine)
	}
	nested := func(owner store.Record, nodeID string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "timeline-nested", Title: "拥有自己节点的任务", OwnerID: owner.ID, OwnerNodeID: nodeID,
			RoleAssignments: map[string][]string{"lead": {first.MemberID}}, AssigneeIDs: []string{first.MemberID},
			Schedule: &store.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: min(800)},
		}, "")
		must(t, err)
		setPlan(task, store.RecordPlanNodeSchedule{NodeID: "intake", Schedule: store.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: min(50)}})
		return task
	}
	selectedTask := nested(parent, "")
	outer := newParent("外层节点容器")
	nested(outer, "intake")
	nestedView, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "直接选中有节点的任务", Visibility: "shared", SpaceID: space.ID,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "timeline-nested"}},
	})
	must(t, err)
	nestedOnly, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, nestedView.ID, input)
	must(t, err)
	if len(nestedOnly.Items) != 1 || nestedOnly.Items[0].RecordID != selectedTask.ID || nestedOnly.Items[0].Kind != "node" ||
		nestedOnly.Items[0].AllocatedMinutes == nil || *nestedOnly.Items[0].AllocatedMinutes != "50" {
		t.Fatalf("direct nested workflow was double-counted or included an outer-bound task's own nodes: %+v", nestedOnly)
	}
	expandedView := input
	expandedView.Search, expandedView.Limit = parent.Title, 10
	expandedOnly, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, expandedView)
	must(t, err)
	if !slices.ContainsFunc(expandedOnly.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.RecordID == selectedTask.ID && item.Kind == "subtask" && item.ParentRecordID == parent.ID &&
			item.AllocatedMinutes != nil && *item.AllocatedMinutes == "800"
	}) {
		t.Fatalf("an expanded-only task lost its native schedule: %+v", expandedOnly)
	}
	combinedView, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "任务来源与父项展开", Visibility: "shared", SpaceID: space.ID,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}, {ProjectID: project.ID, TypeID: "timeline-nested"}},
	})
	must(t, err)
	for _, scenario := range []struct{ nodeID, kind, minutes string }{
		{nodeID: "intake", kind: "node", minutes: "50"},
		{nodeID: "no-matching-node", kind: "subtask", minutes: "800"},
	} {
		filtered := input
		filtered.Limit = 100
		filtered.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: project.ID, TypeID: "timeline-nested", NodeIDs: []string{scenario.nodeID}}}
		result, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, combinedView.ID, filtered)
		must(t, err)
		matches := slices.DeleteFunc(slices.Clone(result.Items), func(item panoramafixture.WorkloadTimelineItem) bool {
			return item.RecordID != selectedTask.ID
		})
		if len(matches) != 1 || matches[0].Kind != scenario.kind || matches[0].AllocatedMinutes == nil || *matches[0].AllocatedMinutes != scenario.minutes {
			t.Fatalf("filtered task source suppressed or double-counted unrestricted parent expansion for %s: %+v", scenario.nodeID, matches)
		}
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	empty, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, input)
	must(t, err)
	if len(empty.Items) != 0 || len(empty.Members) != 0 {
		t.Fatalf("timeline retained member details after team workload was revoked: %+v", empty)
	}
}
