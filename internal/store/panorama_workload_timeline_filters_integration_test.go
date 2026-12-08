package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestPanoramaWorkloadTimelineFiltersOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	const highRows, tied, pinned, missing = "chen", "fang", "zhou", "lin"
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{Name: "排期排序观察", MemberIDs: []string{viewer.MemberID}})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "节点排期筛选")
	must(t, err)
	config := nodeFlowConfiguration()
	for _, node := range []*store.ProjectWorkflowNode{&config.Workflows[0].NodeFlow.Nodes[0], &config.Workflows[0].NodeFlow.Nodes[1]} {
		node.DefaultScheduleMode = store.NodeScheduleModeDynamic
	}
	policy := &store.WorkItemActionPolicy{TeamWorkload: &store.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types[0].ActionPolicy = policy
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "普通任务", IsTask: true, ActionPolicy: policy})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	for _, member := range []string{highRows, tied, pinned, missing} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member, "member")
		must(t, err)
	}
	createProject := func(name string, members ...string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		for _, member := range members {
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member, "editor")
			must(t, err)
		}
		return project
	}
	first := createProject("筛选这一来源", pinned, viewer.MemberID)
	second := createProject("保留这一来源", highRows, tied, viewer.MemberID)
	private := createProject("观察者无法读取", pinned)
	const day = "2026-12-08"
	schedule := func(minutes int) *store.Schedule {
		return &store.Schedule{StartDate: day, DueDate: day, EstimateMinutes: &minutes}
	}
	parent := func(projectID, member, name string, intake, build int) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: "delivery", Title: name,
			RoleAssignments: map[string][]string{"lead": {member}, "developer": {member}},
		}, "")
		must(t, err)
		nodes := []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: *schedule(intake)}}
		if build > 0 {
			nodes = append(nodes, store.RecordPlanNodeSchedule{NodeID: "build", Schedule: *schedule(build)})
		}
		_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, projectID, item.ID, store.UpdateRecordPlanInput{
			RecordRevision: planRootRevisionFixture(t, repo, admin, projectID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, projectID, item.ID), RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: nodes},
		})
		must(t, err)
		return item
	}
	ordinary := func(projectID, parentID, member, title string, plan *store.Schedule) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: "timeline-task", Title: title,
			OwnerID: parentID, AssigneeIDs: []string{member}, Schedule: plan,
		}, "")
		must(t, err)
		return task
	}
	old := parent(first.ID, pinned, "固定旧节点定义", 60, 40)
	other := parent(second.ID, highRows, "未筛选来源完整节点", 15, 10)
	parent(second.ID, highRows, "另一条计划工作项", 30, 0)
	parent(second.ID, tied, "与首个项目人员分钟数相同", 90, 0)
	parent(private.ID, pinned, "安全隔离项目", 15, 0)
	excluded := ordinary(first.ID, old.ID, pinned, "被节点来源限制的普通任务", schedule(500))
	retained := ordinary(second.ID, other.ID, highRows, "未筛选来源的普通任务", schedule(20))
	blank := ordinary(second.ID, other.ID, missing, "没有分钟可排序", nil)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	graph := draft.Workflows[0].NodeFlow
	graph.Nodes[0].Name = "新版受理"
	graph.Nodes[1].ID = "assemble"
	for i := range graph.Edges {
		if graph.Edges[i].From == "build" {
			graph.Edges[i].From = "assemble"
		}
		if graph.Edges[i].To == "build" {
			graph.Edges[i].To = "assemble"
		}
	}
	updatedRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), first.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, first.ID, projectConfig.Revision, updatedRelease.Revision)
	must(t, err)
	newItem := parent(first.ID, pinned, "固定新版节点定义", 30, 0)
	filter := store.PanoramaWorkloadTimelineNodeFilter{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}
	defaults := &store.PanoramaWorkloadTimelineDefaults{
		Scope: "team", IncludeDirectSubtasks: true, IncludeUnscheduled: true,
		NodeFilters: []store.PanoramaWorkloadTimelineNodeFilter{filter}, MemberSort: "allocated_minutes_desc",
	}
	settings := store.PanoramaViewInput{Name: "节点筛选与人员排序", SpaceID: space.ID, Visibility: "shared",
		Sources:                  []store.PanoramaViewSource{{ProjectID: first.ID, TypeID: "delivery"}, {ProjectID: second.ID, TypeID: "delivery"}, {ProjectID: private.ID, TypeID: "delivery"}},
		WorkloadTimelineDefaults: defaults,
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), settings)
	must(t, err)
	timelineFilter := panoramafixture.WorkloadTimelineNodeFilter{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}
	timeline := panoramafixture.WorkloadTimelineInput{Scope: "team", DateRange: panoramafixture.MetricDateRange{StartDate: day, EndDate: day},
		IncludeDirectSubtasks: true, IncludeUnscheduled: true, NodeFilters: []panoramafixture.WorkloadTimelineNodeFilter{timelineFilter}, MemberSort: defaults.MemberSort,
	}
	query := func(viewID string, input panoramafixture.WorkloadTimelineInput) panoramafixture.PanoramaWorkloadTimeline {
		t.Helper()
		value, err := queryPanoramaWorkloadTimeline(repo, ctx, viewer, viewID, input)
		must(t, err)
		return value
	}
	assertOrder := func(page panoramafixture.PanoramaWorkloadTimeline, expected ...string) {
		t.Helper()
		memberIDs := make([]string, 0, len(page.Members))
		for _, member := range page.Members {
			memberIDs = append(memberIDs, member.MemberID)
		}
		var itemBlocks []string
		for _, row := range page.Items {
			if len(itemBlocks) == 0 || itemBlocks[len(itemBlocks)-1] != row.MemberID {
				itemBlocks = append(itemBlocks, row.MemberID)
			}
		}
		if !slices.Equal(memberIDs, expected) || !slices.Equal(itemBlocks, expected) {
			t.Fatalf("wrong member or item group order: members=%v rows=%v want %v", memberIDs, itemBlocks, expected)
		}
	}
	page := query(view.ID, timeline)
	assertOrder(page, tied, pinned, highRows, missing)
	if len(page.Items) != 8 || page.Members[1].ScheduledWorkItemCount != 2 || page.Members[1].ScheduledCount != 2 ||
		page.Members[2].ScheduledWorkItemCount != 3 || page.Members[2].ScheduledCount != 4 ||
		page.Members[3].ScheduledWorkItemCount != 0 || page.Members[3].AllocatedMinutes != nil {
		t.Fatalf("schedule bars, distinct work items, or missing totals were mixed: %+v", page)
	}
	oldName := config.Workflows[0].NodeFlow.Nodes[0].Name
	for _, row := range page.Items {
		if row.RecordID == excluded.ID || row.ProjectID == private.ID || (row.ProjectID == first.ID && row.NodeID != "intake") {
			t.Fatalf("filtered or unauthorized row exposed: %+v", row)
		}
	}
	for _, match := range []struct{ id, node, name string }{{old.ID, "intake", oldName}, {newItem.ID, "intake", "新版受理"},
		{other.ID, "build", "实施"}, {retained.ID, "", retained.Title}, {blank.ID, "", blank.Title}} {
		if !slices.ContainsFunc(page.Items, func(row panoramafixture.WorkloadTimelineItem) bool {
			return row.RecordID == match.id && row.NodeID == match.node && row.Name == match.name
		}) {
			t.Fatalf("missing selected historical/current node or unfiltered source row: %+v", match)
		}
	}
	for _, order := range []struct {
		sort string
		want []string
	}{
		{"allocated_minutes_asc", []string{highRows, tied, pinned, missing}},
		{"scheduled_work_items_asc", []string{missing, tied, pinned, highRows}},
		{"scheduled_work_items_desc", []string{highRows, pinned, tied, missing}},
	} {
		asc := timeline
		asc.MemberSort = order.sort
		assertOrder(query(view.ID, asc), order.want...)
	}
	detail, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(viewer), view.ID)
	must(t, err)
	if !detail.HasWorkloadTimelineDefaults ||
		(detail.CanEdit && !reflect.DeepEqual(detail.WorkloadTimelineDefaults, defaults)) {
		t.Fatalf("saved node selectors and member order were not reopened: %+v", detail)
	}
	saved := panoramafixture.WorkloadTimelineInput{DateRange: timeline.DateRange, UseViewDefaults: true}
	if opened := query(view.ID, saved); !reflect.DeepEqual(opened, page) {
		t.Fatalf("saved filters or member sort differed from manual query: %+v", opened)
	}
	limit := timeline
	limit.Limit = 1
	start := query(view.ID, limit)
	if start.NextCursor == "" || len(start.Items) != 1 || start.Items[0].MemberID != tied {
		t.Fatalf("expected a sorted continuation: %+v", start)
	}
	limit.Cursor = start.NextCursor
	if next := query(view.ID, limit); len(next.Items) != 1 || next.Items[0].MemberID != pinned || next.Members[0].ScheduledWorkItemCount != 2 {
		t.Fatalf("continuation split the sort or ignored the full member summary: %+v", next)
	}
	wrongSort := limit
	wrongSort.MemberSort = "allocated_minutes_asc"
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, wrongSort)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	wrongFilter := limit
	wrongFilter.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"build"}}}
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, wrongFilter)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	wrongFilter.Cursor, wrongFilter.Limit = "", 0
	historical := query(view.ID, wrongFilter)
	var firstRows []panoramafixture.WorkloadTimelineItem
	for _, row := range historical.Items {
		if row.ProjectID == first.ID {
			firstRows = append(firstRows, row)
		}
	}
	if len(firstRows) != 1 || firstRows[0].RecordID != old.ID || firstRows[0].NodeID != "build" || firstRows[0].Name != "实施" {
		t.Fatalf("retired node did not remain selectable on the historical pin alone: %+v", firstRows)
	}
	unreadable := timeline
	unreadable.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: private.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}}
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, unreadable)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_node_filters")
	unconfigured := timeline
	unconfigured.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: first.ID, TypeID: "timeline-task", NodeIDs: []string{"intake"}}}
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, unconfigured)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_node_filters")
	privateDefaults := *defaults
	privateDefaults.NodeFilters = []store.PanoramaWorkloadTimelineNodeFilter{{ProjectID: private.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}}
	settings.WorkloadTimelineDefaults = &privateDefaults
	otherView, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), settings)
	must(t, err)
	detail, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(viewer), otherView.ID)
	must(t, err)
	if detail.HasWorkloadTimelineDefaults || detail.WorkloadTimelineDefaults != nil {
		t.Fatalf("unreadable saved source escaped the generic availability projection: %+v", detail)
	}
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, otherView.ID, saved)
	requireDomainError(t, err, http.StatusConflict, "panorama_workload_defaults_unavailable")
	if explicit := query(otherView.ID, timeline); !reflect.DeepEqual(explicit.WorkloadTimelinePage, page.WorkloadTimelinePage) {
		t.Fatalf("unavailable defaults changed explicit readable node selection: %+v", explicit)
	}
	saved.Limit = 1
	saved.Cursor = query(view.ID, saved).NextCursor
	if saved.Cursor == "" {
		t.Fatal("test needs a saved-settings cursor")
	}
	modified := *defaults
	modified.NodeFilters = []store.PanoramaWorkloadTimelineNodeFilter{{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"build"}}}
	current, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(admin), view.ID)
	must(t, err)
	input := store.PanoramaViewEditInput{Revision: current.Revision, WorkloadTimelineDefaults: &modified}
	_, err = viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(admin), view.ID, input)
	must(t, err)
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, view.ID, saved)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
}
