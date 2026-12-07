package store_test

import (
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/searchfixture"
)

func catalogSearchGroup(t *testing.T, result searchfixture.GlobalSearchResult, category string) searchfixture.SearchGroup {
	t.Helper()
	for _, group := range result.Groups {
		if group.Category == category {
			return group
		}
	}
	t.Fatalf("missing search group %q in %+v", category, result.Groups)
	return searchfixture.SearchGroup{}
}

func searchCatalogTitle(t *testing.T, repo *store.Store, actor store.Principal, category, title string) searchfixture.SearchGroup {
	t.Helper()
	result, err := globalSearch(repo, t.Context(), actor, searchfixture.GlobalSearchInput{Query: title, Categories: []string{category}})
	must(t, err)
	return catalogSearchGroup(t, result, category)
}

type searchCatalogReference struct {
	kind, projectID, spaceID, ownerKind, ownerID, path string
}

func assertSearchCatalogReference(t *testing.T, item searchfixture.SearchItem, want searchCatalogReference) {
	t.Helper()
	got := searchCatalogReference{
		kind: item.Kind, projectID: item.ProjectID, spaceID: item.SpaceID,
		ownerKind: item.OwnerKind, ownerID: item.OwnerID, path: item.APIPath,
	}
	if got != want || item.CreatedAt.IsZero() || item.UpdatedAt.IsZero() ||
		!slices.Equal(item.MatchedScopes, []string{"title"}) || item.Snippet.Text == "" {
		t.Fatalf("unexpected catalog result %+v, want reference %+v", item, want)
	}
}

func TestGlobalSearchCatalogViewsAndProjectsRespectLiveAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	outsider := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}

	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "目录读取许可", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	protectedType, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "目录受限类型", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: "sealed", Key: "sealed", Name: "受限条目", ReadGroupIDs: []string{protectedType.ID},
	})
	const query = "目录校验"
	project := newSearchAcceptanceProject(t, repo, admin, query+"项目", definition)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, outsider.MemberID, "viewer")
	must(t, err)
	groupAccess := store.ViewAccessSettings{Mode: "restricted", GroupGrants: []store.ViewAccessGroupGrant{
		{GroupID: group.ID, Role: "viewer"},
	}}
	private, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(reader), project.ID, store.ViewInput{
		Name: query + "个人视图", TypeID: "bug", Visibility: "private", Mode: "list",
	})
	must(t, err)
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: query + "共享视图", TypeID: "bug", Visibility: "shared", Mode: "list",
	})
	must(t, err)
	restricted, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: query + "组内视图", TypeID: "bug", Visibility: "shared", Mode: "list", Access: &groupAccess,
	})
	must(t, err)
	hiddenType, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: query + "类型受限视图", TypeID: "sealed", Visibility: "shared", Mode: "list",
	})
	must(t, err)
	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: query + "空间全景", SpaceID: project.SpaceID, Visibility: "shared", Access: &groupAccess,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	})
	must(t, err)

	views := func(actor store.Principal, title string) searchfixture.SearchGroup {
		t.Helper()
		return searchCatalogTitle(t, repo, actor, searchfixture.SearchViews, title)
	}
	projectPath := "/open/v1/projects/" + project.ID
	privateHit := views(reader, private.Name)
	assertSearchItemIDs(t, privateHit, 1, private.ID)
	assertSearchCatalogReference(t, privateHit.Items[0], searchCatalogReference{
		kind: "view", projectID: project.ID, spaceID: project.SpaceID,
		ownerKind: "project", ownerID: project.ID, path: projectPath + "/views/" + private.ID,
	})
	assertSearchItemIDs(t, views(admin, private.Name), 0)
	assertSearchItemIDs(t, views(outsider, private.Name), 0)
	assertSearchItemIDs(t, views(outsider, shared.Name), 1, shared.ID)
	assertSearchItemIDs(t, views(reader, hiddenType.Name), 0)
	assertSearchItemIDs(t, views(admin, hiddenType.Name), 1, hiddenType.ID)
	assertSearchItemIDs(t, views(reader, restricted.Name), 1, restricted.ID)
	assertSearchItemIDs(t, views(outsider, restricted.Name), 0)
	assertSearchItemIDs(t, views(reader, panorama.Name), 0)

	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, reader.MemberID, "member")
	must(t, err)
	panoramaHit := views(reader, panorama.Name)
	assertSearchItemIDs(t, panoramaHit, 1, panorama.ID)
	assertSearchCatalogReference(t, panoramaHit.Items[0], searchCatalogReference{
		kind: "view", spaceID: project.SpaceID, ownerKind: "space", ownerID: project.SpaceID,
		path: "/open/v1/panorama-views/" + panorama.ID,
	})
	scoped, err := globalSearch(repo, ctx, reader, searchfixture.GlobalSearchInput{
		Query: panorama.Name, Categories: []string{searchfixture.SearchViews}, ProjectIDs: []string{project.ID},
	})
	must(t, err)
	assertSearchItemIDs(t, catalogSearchGroup(t, scoped, searchfixture.SearchViews), 0)

	request := searchfixture.GlobalSearchInput{
		Query: query, Categories: []string{searchfixture.SearchViews, searchfixture.SearchProjects}, Limit: 1,
		SpaceIDs: []string{project.SpaceID},
	}
	first, err := globalSearch(repo, ctx, reader, request)
	must(t, err)
	firstViews, firstProjects := catalogSearchGroup(t, first, searchfixture.SearchViews), catalogSearchGroup(t, first, searchfixture.SearchProjects)
	if firstViews.Total == nil || *firstViews.Total != 4 || firstViews.TotalIsLowerBound ||
		len(firstViews.Items) != 1 || firstViews.NextCursor == "" {
		t.Fatalf("view count or cursor escaped the current permission set: %+v", firstViews)
	}
	assertSearchItemIDs(t, firstProjects, 1, project.ID)
	if firstProjects.Items[0].ProjectID != project.ID || firstProjects.Items[0].SpaceID != project.SpaceID ||
		firstProjects.Items[0].Kind != "project" || firstProjects.Items[0].Title != project.Name ||
		firstProjects.Items[0].APIPath != projectPath+"/workspace" || firstProjects.NextCursor != "" {
		t.Fatalf("wrong project grouping or identity: %+v", firstProjects)
	}
	request.Cursors = map[string]string{searchfixture.SearchViews: firstViews.NextCursor}
	more, err := globalSearch(repo, ctx, reader, request)
	must(t, err)
	moreViews := catalogSearchGroup(t, more, searchfixture.SearchViews)
	if len(moreViews.Items) != 1 || moreViews.Items[0].ID == firstViews.Items[0].ID ||
		moreViews.Total == nil || *moreViews.Total != 4 {
		t.Fatalf("view cursor did not advance its own category: %+v", moreViews)
	}
	assertSearchItemIDs(t, catalogSearchGroup(t, more, searchfixture.SearchProjects), 1, project.ID)

	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, reader.MemberID))
	assertSearchItemIDs(t, views(reader, panorama.Name), 0)
	assertSearchItemIDs(t, views(reader, shared.Name), 1, shared.ID)
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	assertSearchItemIDs(t, views(reader, restricted.Name), 0)
	assertSearchItemIDs(t, views(admin, restricted.Name), 1, restricted.ID)

	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, shared.ID, shared.LifecycleRevision))
	assertSearchItemIDs(t, views(reader, shared.Name), 0)
	_, err = viewsServiceForTest(repo).RestoreViewFromRecycleBin(ctx, viewsActorForTest(admin), project.ID, shared.ID, projectViewTombstoneRevisionFixture(t, repo, admin, project.ID, shared.ID))
	must(t, err)
	assertSearchItemIDs(t, views(reader, shared.Name), 1, shared.ID)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID))
	assertSearchItemIDs(t, views(reader, private.Name), 0)
	assertSearchItemIDs(t, searchCatalogTitle(t, repo, reader, searchfixture.SearchProjects, project.Name), 0)
}

func TestGlobalSearchCatalogChartsFollowOwnerAndApplicationAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	project := newSearchAcceptanceProject(t, repo, admin, "指标目录所属项目", sampleProjectDefinition())
	source := newSearchAcceptanceProject(t, repo, admin, "指标目录其他来源", sampleProjectDefinition())
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, reader.MemberID, "member")
	must(t, err)
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "指标公开视图", TypeID: "bug", Visibility: "shared", Mode: "metrics",
	})
	must(t, err)
	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "指标全景视图", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}, {ProjectID: source.ID, TypeID: "bug"}},
	})
	must(t, err)
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: project.ID}, store.MetricBoardInput{Name: "指标项目看板"})
	must(t, err)
	spaceBoard, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{SpaceID: project.SpaceID}, store.MetricBoardInput{Name: "指标空间看板"})
	must(t, err)
	chartInput := func(name string) store.MetricChartInput {
		return store.MetricChartInput{Name: name, Display: store.MetricChartDisplay{Type: "indicator"},
			Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	}
	viewChart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, chartInput("指标视图数量"))
	must(t, err)
	panoramaChart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), panorama.ID, chartInput("指标跨空间汇总"))
	must(t, err)
	boardChart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, store.MetricBoardChartInput{
		MetricChartInput: chartInput("指标看板数量"),
		Source:           store.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
	})
	must(t, err)
	assertCatalogSearchTitle(t, db, admin.TenantID, "", "chart", boardChart.ID, boardChart.Name)

	charts := func(actor store.Principal, title string) searchfixture.SearchGroup {
		t.Helper()
		return searchCatalogTitle(t, repo, actor, searchfixture.SearchCharts, title)
	}
	projectHit := charts(reader, viewChart.Name)
	assertSearchItemIDs(t, projectHit, 1, viewChart.ID)
	assertSearchCatalogReference(t, projectHit.Items[0], searchCatalogReference{
		kind: "chart", projectID: project.ID, spaceID: project.SpaceID, ownerKind: "project_view", ownerID: view.ID,
		path: "/open/v1/projects/" + project.ID + "/views/" + view.ID + "/charts/" + viewChart.ID,
	})
	panoramaHit := charts(reader, panoramaChart.Name)
	assertSearchItemIDs(t, panoramaHit, 1, panoramaChart.ID)
	assertSearchCatalogReference(t, panoramaHit.Items[0], searchCatalogReference{
		kind: "chart", spaceID: project.SpaceID, ownerKind: "panorama_view", ownerID: panorama.ID,
		path: "/open/v1/panorama-views/" + panorama.ID + "/charts/" + panoramaChart.ID,
	})
	spaceBoardHit := charts(reader, spaceBoard.Name)
	assertSearchItemIDs(t, spaceBoardHit, 1, spaceBoard.ID)
	assertSearchCatalogReference(t, spaceBoardHit.Items[0], searchCatalogReference{
		kind: "dashboard", spaceID: project.SpaceID, ownerKind: "space", ownerID: project.SpaceID,
		path: "/open/v1/metric-boards/" + spaceBoard.ID,
	})

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeProjectsRead}
	credential := installLinkTestApplication(t, repo, admin, project, "指标目录应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	for _, name := range []string{view.Name, panorama.Name} {
		assertSearchItemIDs(t, searchCatalogTitle(t, repo, app, searchfixture.SearchViews, name), 0)
	}
	projectApp := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeProjectsRead})
	appProject := searchCatalogTitle(t, repo, projectApp, searchfixture.SearchProjects, project.Name)
	assertSearchItemIDs(t, appProject, 1, project.ID)
	if appProject.Items[0].APIPath != "/open/v1/projects" {
		t.Fatalf("project search returned a member-only link to an application: %+v", appProject.Items[0])
	}
	boardHit := charts(app, board.Name)
	assertSearchItemIDs(t, boardHit, 1, board.ID)
	assertSearchCatalogReference(t, boardHit.Items[0], searchCatalogReference{
		kind: "dashboard", projectID: project.ID, spaceID: project.SpaceID, ownerKind: "project", ownerID: project.ID,
		path: "/open/v1/metric-boards/" + board.ID,
	})
	for _, actor := range []store.Principal{reader, app} {
		result, err := globalSearch(repo, ctx, actor, searchfixture.GlobalSearchInput{
			Query: boardChart.Name, Categories: []string{searchfixture.SearchCharts},
			ProjectIDs: []string{project.ID}, SpaceIDs: []string{project.SpaceID},
		})
		must(t, err)
		group := catalogSearchGroup(t, result, searchfixture.SearchCharts)
		assertSearchItemIDs(t, group, 1, boardChart.ID)
		assertSearchCatalogReference(t, group.Items[0], searchCatalogReference{
			kind: "chart", projectID: project.ID, spaceID: project.SpaceID, ownerKind: "metric_board", ownerID: board.ID,
			path: "/open/v1/metric-boards/" + board.ID + "/charts/" + boardChart.ID,
		})
	}
	assertSearchItemIDs(t, charts(app, spaceBoard.Name), 0)
	assertSearchItemIDs(t, charts(app, viewChart.Name), 1, viewChart.ID)
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 0)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, source.ID, "viewer")
	must(t, err)
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 1, panoramaChart.ID)
	hidden := newSearchAcceptanceProject(t, repo, admin, "未发布到图表的隐藏来源", sampleProjectDefinition())
	sources := []store.PanoramaViewSource{
		{ProjectID: project.ID, TypeID: "bug"}, {ProjectID: source.ID, TypeID: "bug"}, {ProjectID: hidden.ID, TypeID: "bug"},
	}
	_, err = viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(admin), panorama.ID, store.PanoramaViewEditInput{Revision: panorama.Revision, Sources: &sources})
	must(t, err)
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 1, panoramaChart.ID)

	wrongProject, err := globalSearch(repo, ctx, app, searchfixture.GlobalSearchInput{
		Query: boardChart.Name, Categories: []string{searchfixture.SearchCharts}, ProjectIDs: []string{source.ID},
	})
	must(t, err)
	assertSearchItemIDs(t, catalogSearchGroup(t, wrongProject, searchfixture.SearchCharts), 0)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, source.ID))
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 0)

	_, err = viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, store.ViewAccessInput{
		Revision: view.Revision, ViewAccessSettings: store.ViewAccessSettings{Mode: "restricted"},
	})
	must(t, err)
	assertSearchItemIDs(t, charts(reader, viewChart.Name), 0)
	assertSearchItemIDs(t, charts(app, viewChart.Name), 0)
	assertSearchItemIDs(t, charts(admin, viewChart.Name), 1, viewChart.ID)

	access, err := viewsServiceForTest(repo).UpdateMetricBoardAccess(ctx, viewsActorForTest(admin), board.ID, store.ViewAccessInput{
		Revision: board.Revision, ViewAccessSettings: store.ViewAccessSettings{
			Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}},
		},
	})
	must(t, err)
	assertSearchItemIDs(t, charts(reader, board.Name), 1, board.ID)
	assertSearchItemIDs(t, charts(reader, boardChart.Name), 1, boardChart.ID)
	assertSearchItemIDs(t, charts(app, board.Name), 0)
	assertSearchItemIDs(t, charts(app, boardChart.Name), 0)

	must(t, viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(admin), board.ID, access.Revision))
	assertSearchItemIDs(t, charts(reader, board.Name), 0)
	assertSearchItemIDs(t, charts(admin, boardChart.Name), 0)
	_, err = viewsServiceForTest(repo).RestoreMetricBoardFromRecycleBin(ctx, viewsActorForTest(admin), board.ID, access.Revision+1)
	must(t, err)
	assertSearchItemIDs(t, charts(reader, boardChart.Name), 1, boardChart.ID)
	must(t, viewsServiceForTest(repo).DeleteMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, boardChart.ID, boardChart.Revision))
	assertSearchItemIDs(t, charts(reader, boardChart.Name), 0)
}
