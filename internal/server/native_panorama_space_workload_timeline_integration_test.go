package server_test

import (
	"net/http"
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
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaSpaceWorkloadTimelineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	const selected, other = "chen", "zhou"
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: "排期数据查看者", MemberIDs: []string{viewer.MemberID}})
	must(t, err)
	policy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	createSpace := func(name string, readable bool) (definitionmodel.Space, configmodel.Template) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		if readable {
			_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, viewer.MemberID, "member")
			must(t, err)
		}
		config := projectfixture.NodeFlowDefinition()
		config.Types[0].ActionPolicy = policy
		config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
		config.Types = append(config.Types,
			configmodel.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "任务", IsTask: true, ActionPolicy: policy,
				WorkflowIDs: []string{"timeline-flow"}, DefaultWorkflowID: "timeline-flow"},
			configmodel.ProjectWorkItemType{ID: "timeline-private-task", Key: "timeline-private-task", Name: "参与者任务", IsTask: true, ActionPolicy: policy, Visibility: "participants"},
			configmodel.ProjectWorkItemType{ID: "personal-task", Key: "personal-task", Name: "仅本人任务", IsTask: true})
		config.Workflows = append(config.Workflows, configmodel.ProjectWorkflow{ID: "timeline-flow", Key: "timeline-flow", Name: "排期任务", InitialStatusID: "todo",
			Statuses:    []configmodel.WorkflowStatus{{ID: "todo", Name: "待开始", Category: "todo", Color: "orange"}, {ID: "done", Name: "已完成", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "todo", To: "done"}}})
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		return space, release
	}
	home, homeRelease := createSpace("定位空间", true)
	linked, linkedRelease := createSpace("团队联动空间", true)
	unlinked, unlinkedRelease := createSpace("仅成员范围可见空间", true)
	private, privateRelease := createSpace("无权访问的空间", false)
	project := func(space definitionmodel.Space, template configmodel.Template, name string, readable bool, members ...string) definitionmodel.Project {
		t.Helper()
		p, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, template)
		must(t, err)
		if readable {
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), p.ID, viewer.MemberID, "viewer")
			must(t, err)
		}
		for _, member := range members {
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), p.ID, member, "editor")
			must(t, err)
		}
		return p
	}
	localProject := project(home, homeRelease, "本地排期", true, selected, other)
	linkedProject := project(linked, linkedRelease, "跨空间排期", true, selected)
	unlinkedProject := project(unlinked, unlinkedRelease, "未链接团队的排期", true, selected)
	privateProject := project(private, privateRelease, "未授权排期", false, selected)
	const day = "2026-12-08"
	plan := func(minutes int) *planningmodel.Schedule {
		return &planningmodel.Schedule{StartDate: day, DueDate: day, EstimateMinutes: &minutes}
	}
	parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, localProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "节点交付",
		RoleAssignments: map[string][]string{"lead": {selected}},
	}, "")
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), localProject.ID, parent.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: viewFixturePlanRootRevision(t, repo, admin, localProject.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, localProject.ID, parent.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: *plan(60)}}},
	})
	must(t, err)
	task := func(projectID, kind, title, member, ownerID, nodeID string, schedule *planningmodel.Schedule) workitemmodel.Record {
		t.Helper()
		created, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title,
			AssigneeIDs: []string{member}, OwnerID: ownerID, OwnerNodeID: nodeID, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return created
	}
	child := task(localProject.ID, "timeline-task", "绑定节点的任务", selected, parent.ID, "intake", plan(25))
	localItem := task(localProject.ID, "timeline-task", "本项目普通任务", selected, "", "", plan(30))
	linkedItem := task(linkedProject.ID, "timeline-task", "跨空间普通任务", selected, "", "", plan(45))
	unlinkedItem := task(unlinkedProject.ID, "timeline-task", "仅成员范围的任务", selected, "", "", plan(55))
	task(privateProject.ID, "timeline-task", "未授权任务", selected, "", "", plan(999))
	task(localProject.ID, "timeline-private-task", "限制参与人的任务", selected, "", "", plan(260))
	task(localProject.ID, "personal-task", "缺少团队规则的任务", selected, "", "", plan(230))
	task(localProject.ID, "timeline-task", "另外人员的任务", other, "", "", plan(300))
	// Empty private type definitions cannot consume the discovered-source budget.
	_, err = db.ExecContext(ctx, `INSERT INTO entity_types (tenant_id,project_id,id,key,name,is_task,visibility,action_policy)
		SELECT $1,$2,'hidden-'||n,'hidden-'||n,'hidden-'||n,true,'participants','{"teamWorkload":{}}'::jsonb
		FROM generate_series(1,205) n`, admin.TenantID, localProject.ID)
	must(t, err)
	team, err := repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, planningfixture.CreatePlanningTeamInput{Name: "联动团队", Visibility: "spaces",
		SpaceIDs: []string{home.ID, linked.ID}, MemberIDs: []string{selected},
	})
	must(t, err)
	base := panoramafixture.WorkloadTimelineInput{Scope: "team", IncludeNodeTasks: true, MemberIDs: []string{selected},
		DateRange: panoramafixture.MetricDateRange{StartDate: day, EndDate: day},
	}
	query := func(input panoramafixture.WorkloadTimelineInput) panoramafixture.WorkloadTimelinePage {
		t.Helper()
		page, err := repo.Panorama.QuerySpaceWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), home.ID, input)
		must(t, err)
		return page
	}
	assertRecords := func(page panoramafixture.WorkloadTimelinePage, expected ...string) {
		t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.RecordID)
		}
		if !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(expected))) {
			t.Fatalf("unexpected scope results: %+v", page)
		}
	}
	all := query(base)
	assertRecords(all, parent.ID, localItem.ID, linkedItem.ID, unlinkedItem.ID)
	if len(all.Members) != 1 || all.Members[0].MemberID != selected || all.Members[0].AllocatedMinutes == nil || *all.Members[0].AllocatedMinutes != "190" {
		t.Fatalf("cross-project total changed or leaked another participant: %+v", all.Members)
	}
	if !slices.ContainsFunc(all.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
		return item.RecordID == parent.ID && item.NodeID == "intake" && len(item.NodeTasks) == 1 && item.NodeTasks[0].RecordID == child.ID
	}) {
		t.Fatalf("automatic sources lost pinned nodes or bound task details: %+v", all.Items)
	}
	if !slices.Equal(all.Days, []panoramafixture.WorkloadTimelineDay{{Date: day, Working: true, AvailableMinutes: 480}}) ||
		!slices.Equal(all.Members[0].DailyMinutes, []int{190}) {
		t.Fatalf("the load of the day is wrong: %+v %+v", all.Days, all.Members[0])
	}
	for _, item := range all.Items {
		wantType, wantName, wantCategory, wantColor := "任务", "待开始", "todo", "orange"
		if item.RecordID == parent.ID {
			wantType, wantName, wantCategory, wantColor = "交付事项", "", "in_progress", ""
		}
		if item.RecordTypeName != wantType || item.StatusName != wantName || item.StatusCategory != wantCategory || item.StatusColor != wantColor {
			t.Errorf("%s is a %q with status %q (%q, %q)", item.RecordTitle, item.RecordTypeName, item.StatusName, item.StatusCategory, item.StatusColor)
		}
	}
	everyone := base
	everyone.MemberIDs = nil
	assertRecords(query(everyone))
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, other, "member")
	must(t, err)
	if people := query(everyone); len(people.Items) != 1 || people.Members[0].MemberID != other || !slices.Equal(people.Members[0].DailyMinutes, []int{300}) {
		t.Fatalf("the query without people does not cover the space members: %+v", people)
	}
	byTeam := base
	byTeam.MemberIDs, byTeam.TeamIDs = nil, []string{team.ID}
	assertRecords(query(byTeam), parent.ID, localItem.ID, linkedItem.ID)
	byTeam.MemberIDs = []string{other}
	assertRecords(query(byTeam))
	byTeam.MemberIDs = []string{selected}
	assertRecords(query(byTeam), parent.ID, localItem.ID, linkedItem.ID)
	filtered := base
	filtered.NodeFilters = []panoramafixture.WorkloadTimelineNodeFilter{{ProjectID: localProject.ID, TypeID: "delivery", NodeIDs: []string{"build"}}}
	assertRecords(query(filtered), localItem.ID, linkedItem.ID, unlinkedItem.ID)
	for _, invalid := range []panoramafixture.WorkloadTimelineInput{
		{DateRange: base.DateRange}, {Scope: "personal", MemberIDs: base.MemberIDs, DateRange: base.DateRange},
		{Scope: "team", MemberIDs: base.MemberIDs, IncludeDirectSubtasks: true, DateRange: base.DateRange},
	} {
		_, err = repo.Panorama.QuerySpaceWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), home.ID, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_timeline")
	}
	_, err = repo.Panorama.QuerySpaceWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), private.ID, base)
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = repo.Panorama.QuerySpaceWorkloadTimeline(ctx, viewFixtureSubject(t, testworld.Actor{TenantID: admin.TenantID, AppID: "all-workload-app"}), home.ID, base)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	paged := base
	paged.Limit = 1
	first := query(paged)
	if first.NextCursor == "" || len(first.Items) != 1 || first.Members[0].ScheduledWorkItemCount != 4 {
		t.Fatalf("all-source paging returned a partial member summary: %+v", first)
	}
	paged.Cursor = first.NextCursor
	second := query(paged)
	if len(second.Items) != 1 || second.Items[0].RecordID == first.Items[0].RecordID {
		t.Fatalf("all-source continuation repeated the first item: %+v", second)
	}
	saved, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{Name: "已保存选定来源", SpaceID: home.ID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: localProject.ID, TypeID: "timeline-task"}},
	})
	must(t, err)
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), saved.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), linkedProject.ID, viewer.MemberID))
	_, err = repo.Panorama.QuerySpaceWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), home.ID, paged)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertRecords(query(base), parent.ID, localItem.ID, unlinkedItem.ID)
}
