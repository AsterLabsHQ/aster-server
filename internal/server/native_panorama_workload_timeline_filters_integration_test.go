package server_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadTimelineFiltersOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	const highRows, tied, pinned, missing = "chen", "fang", "zhou", "lin"
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: "排期排序观察", MemberIDs: []string{viewer.MemberID}})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点排期筛选")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	for _, node := range []*configmodel.ProjectWorkflowNode{&config.Workflows[0].NodeFlow.Nodes[0], &config.Workflows[0].NodeFlow.Nodes[1]} {
		node.DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
	}
	policy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types[0].ActionPolicy = policy
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "普通任务", IsTask: true, ActionPolicy: policy})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	for _, member := range []string{highRows, tied, pinned, missing} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member, "member")
		must(t, err)
	}
	createProject := func(name string, members ...string) definitionmodel.Project {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, member := range members {
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member, "editor")
			must(t, err)
		}
		return project
	}
	first := createProject("筛选这一来源", pinned, viewer.MemberID)
	second := createProject("保留这一来源", highRows, tied, viewer.MemberID)
	private := createProject("观察者无法读取", pinned)
	const day = "2026-12-08"
	schedule := func(minutes int) *planningmodel.Schedule {
		return &planningmodel.Schedule{StartDate: day, DueDate: day, EstimateMinutes: &minutes}
	}
	parent := func(projectID, member, name string, intake, build int) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: name,
			RoleAssignments: map[string][]string{"lead": {member}, "developer": {member}},
		}, "")
		must(t, err)
		nodes := []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: *schedule(intake)}}
		if build > 0 {
			nodes = append(nodes, planningmodel.RecordPlanNodeSchedule{NodeID: "build", Schedule: *schedule(build)})
		}
		_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), projectID, item.ID, planningbiz.UpdateRecordPlanInput{
			RecordRevision: viewFixturePlanRootRevision(t, repo, admin, projectID, item.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, projectID, item.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: nodes},
		})
		must(t, err)
		return item
	}
	ordinary := func(projectID, parentID, member, title string, plan *planningmodel.Schedule) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, workitemmodel.CreateWorkItemInput{TypeID: "timeline-task", Title: title,
			OwnerID: parentID, AssigneeIDs: []string{member}, Schedule: (*workitemmodel.Schedule)(plan),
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
	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), first.ID)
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
	updatedRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, first.ID, updatedRelease)
	must(t, err)
	newItem := parent(first.ID, pinned, "固定新版节点定义", 30, 0)
	filter := viewsmodel.PanoramaWorkloadTimelineNodeFilter{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}
	defaults := &viewsmodel.PanoramaWorkloadTimelineDefaults{
		Scope: "team", IncludeDirectSubtasks: true, IncludeUnscheduled: true,
		NodeFilters: []viewsmodel.PanoramaWorkloadTimelineNodeFilter{filter}, MemberSort: "allocated_minutes_desc",
	}
	settings := viewsmodel.PanoramaViewInput{Name: "节点筛选与人员排序", SpaceID: space.ID, Visibility: "shared",
		Sources:                  []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "delivery"}, {ProjectID: second.ID, TypeID: "delivery"}, {ProjectID: private.ID, TypeID: "delivery"}},
		WorkloadTimelineDefaults: defaults,
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), settings)
	must(t, err)
	timelineFilter := panoramafixture.WorkloadTimelineNodeFilter{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}
	timeline := panoramafixture.WorkloadTimelineInput{Scope: "team", DateRange: panoramafixture.MetricDateRange{StartDate: day, EndDate: day},
		IncludeDirectSubtasks: true, IncludeUnscheduled: true, NodeFilters: []panoramafixture.WorkloadTimelineNodeFilter{timelineFilter}, MemberSort: defaults.MemberSort,
	}
	query := func(viewID string, input panoramafixture.WorkloadTimelineInput) panoramafixture.PanoramaWorkloadTimeline {
		t.Helper()
		value, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), viewID, input)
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
	detail, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, viewer), view.ID)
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
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, wrongSort)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	wrongFilter := limit
	wrongFilter.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"build"}}}
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, wrongFilter)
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
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, unreadable)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_node_filters")
	unconfigured := timeline
	unconfigured.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: first.ID, TypeID: "timeline-task", NodeIDs: []string{"intake"}}}
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, unconfigured)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_node_filters")
	privateDefaults := *defaults
	privateDefaults.NodeFilters = []viewsmodel.PanoramaWorkloadTimelineNodeFilter{{ProjectID: private.ID, TypeID: "delivery", NodeIDs: []string{"intake"}}}
	settings.WorkloadTimelineDefaults = &privateDefaults
	otherView, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), settings)
	must(t, err)
	detail, err = repo.Views.PanoramaView(ctx, viewFixtureActor(t, viewer), otherView.ID)
	must(t, err)
	if detail.HasWorkloadTimelineDefaults || detail.WorkloadTimelineDefaults != nil {
		t.Fatalf("unreadable saved source escaped the generic availability projection: %+v", detail)
	}
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), otherView.ID, saved)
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
	modified.NodeFilters = []viewsmodel.PanoramaWorkloadTimelineNodeFilter{{ProjectID: first.ID, TypeID: "delivery", NodeIDs: []string{"build"}}}
	current, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, admin), view.ID)
	must(t, err)
	input := viewsmodel.PanoramaViewEditInput{Revision: current.Revision, WorkloadTimelineDefaults: &modified}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), view.ID, input)
	must(t, err)
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, saved)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
}
