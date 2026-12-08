package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestPanoramaSpaceWorkloadTimelineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	const selected, other = "chen", "zhou"
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{Name: "排期数据查看者", MemberIDs: []string{viewer.MemberID}})
	must(t, err)
	policy := &store.WorkItemActionPolicy{TeamWorkload: &store.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	createSpace := func(name string, readable bool) (store.Space, int64) {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		if readable {
			_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, viewer.MemberID, "member")
			must(t, err)
		}
		config := nodeFlowConfiguration()
		config.Types[0].ActionPolicy = policy
		config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = store.NodeScheduleModeDynamic
		config.Types = append(config.Types,
			store.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "任务", IsTask: true, ActionPolicy: policy},
			store.ProjectWorkItemType{ID: "timeline-private-task", Key: "timeline-private-task", Name: "参与者任务", IsTask: true, ActionPolicy: policy, Visibility: "participants"},
			store.ProjectWorkItemType{ID: "personal-task", Key: "personal-task", Name: "仅本人任务", IsTask: true})
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		return space, release.Revision
	}
	home, homeRelease := createSpace("定位空间", true)
	linked, linkedRelease := createSpace("团队联动空间", true)
	unlinked, unlinkedRelease := createSpace("仅成员范围可见空间", true)
	private, privateRelease := createSpace("无权访问的空间", false)
	project := func(space store.Space, revision int64, name string, readable bool, members ...string) store.Project {
		t.Helper()
		p, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, revision)
		must(t, err)
		if readable {
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), p.ID, viewer.MemberID, "viewer")
			must(t, err)
		}
		for _, member := range members {
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), p.ID, member, "editor")
			must(t, err)
		}
		return p
	}
	localProject := project(home, homeRelease, "本地排期", true, selected, other)
	linkedProject := project(linked, linkedRelease, "跨空间排期", true, selected)
	unlinkedProject := project(unlinked, unlinkedRelease, "未链接团队的排期", true, selected)
	privateProject := project(private, privateRelease, "未授权排期", false, selected)
	const day = "2026-12-08"
	plan := func(minutes int) *store.Schedule {
		return &store.Schedule{StartDate: day, DueDate: day, EstimateMinutes: &minutes}
	}
	parent, err := createRecordForTest(repo, ctx, admin, localProject.ID, store.CreateRecordInput{TypeID: "delivery", Title: "节点交付",
		RoleAssignments: map[string][]string{"lead": {selected}},
	}, "")
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, localProject.ID, parent.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, localProject.ID, parent.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, localProject.ID, parent.ID), RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: *plan(60)}}},
	})
	must(t, err)
	task := func(projectID, kind, title, member, ownerID, nodeID string, schedule *store.Schedule) store.Record {
		t.Helper()
		created, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: kind, Title: title,
			AssigneeIDs: []string{member}, OwnerID: ownerID, OwnerNodeID: nodeID, Schedule: schedule,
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
	team, err := store.PlanningForTest(repo).CreatePlanningTeam(ctx, admin, planningfixture.CreatePlanningTeamInput{Name: "联动团队", Visibility: "spaces",
		SpaceIDs: []string{home.ID, linked.ID}, MemberIDs: []string{selected},
	})
	must(t, err)
	base := panoramafixture.WorkloadTimelineInput{Scope: "team", IncludeNodeTasks: true, MemberIDs: []string{selected},
		DateRange: panoramafixture.MetricDateRange{StartDate: day, EndDate: day},
	}
	query := func(input panoramafixture.WorkloadTimelineInput) panoramafixture.WorkloadTimelinePage {
		t.Helper()
		page, err := querySpaceWorkloadTimeline(repo, ctx, viewer, home.ID, input)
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
		{Scope: "team", DateRange: base.DateRange}, {Scope: "personal", MemberIDs: base.MemberIDs, DateRange: base.DateRange},
		{Scope: "team", MemberIDs: base.MemberIDs, IncludeDirectSubtasks: true, DateRange: base.DateRange},
	} {
		_, err = querySpaceWorkloadTimeline(repo, ctx, viewer, home.ID, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_workload_timeline")
	}
	_, err = querySpaceWorkloadTimeline(repo, ctx, viewer, private.ID, base)
	requireStatus(t, err, http.StatusNotFound)
	_, err = querySpaceWorkloadTimeline(repo, ctx, store.Principal{TenantID: admin.TenantID, AppID: "all-workload-app"}, home.ID, base)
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
	saved, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "已保存选定来源", SpaceID: home.ID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: localProject.ID, TypeID: "timeline-task"}},
	})
	must(t, err)
	_, err = queryPanoramaWorkloadTimeline(repo, ctx, viewer, saved.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), linkedProject.ID, viewer.MemberID))
	_, err = querySpaceWorkloadTimeline(repo, ctx, viewer, home.ID, paged)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertRecords(query(base), parent.ID, localItem.ID, unlinkedItem.ID)
}
