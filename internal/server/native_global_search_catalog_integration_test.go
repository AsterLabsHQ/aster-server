package server_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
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

func searchCatalogTitle(t *testing.T, repo *projectfixture.World, actor testworld.Actor, category, title string) searchfixture.SearchGroup {
	t.Helper()
	result, err := globalSearchNative(t, repo, t.Context(), actor, searchfixture.GlobalSearchInput{Query: title, Categories: []string{category}})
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
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}

	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "目录读取许可", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	protectedType, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "目录受限类型", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "sealed", Key: "sealed", Name: "受限条目", ReadGroupIDs: []string{protectedType.ID},
	})
	const query = "目录校验"
	project := newSearchAcceptanceProject(t, repo, admin, query+"项目", definition)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, outsider.MemberID, "viewer")
	must(t, err)
	groupAccess := viewsmodel.ViewAccessSettings{Mode: "restricted", GroupGrants: []viewsmodel.ViewAccessGroupGrant{
		{GroupID: group.ID, Role: "viewer"},
	}}
	private, err := repo.Views.CreateView(ctx, viewFixtureActor(t, reader), project.ID, viewsmodel.ViewInput{
		Name: query + "个人视图", TypeID: "bug", Visibility: "private", Mode: "list",
	})
	must(t, err)
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: query + "共享视图", TypeID: "bug", Visibility: "shared", Mode: "list",
	})
	must(t, err)
	restricted, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: query + "组内视图", TypeID: "bug", Visibility: "shared", Mode: "list", Access: &groupAccess,
	})
	must(t, err)
	hiddenType, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: query + "类型受限视图", TypeID: "sealed", Visibility: "shared", Mode: "list",
	})
	must(t, err)
	panorama, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: query + "空间全景", SpaceID: project.SpaceID, Visibility: "shared", Access: &groupAccess,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	})
	must(t, err)

	views := func(actor testworld.Actor, title string) searchfixture.SearchGroup {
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

	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), project.SpaceID, reader.MemberID, "member")
	must(t, err)
	panoramaHit := views(reader, panorama.Name)
	assertSearchItemIDs(t, panoramaHit, 1, panorama.ID)
	assertSearchCatalogReference(t, panoramaHit.Items[0], searchCatalogReference{
		kind: "view", spaceID: project.SpaceID, ownerKind: "space", ownerID: project.SpaceID,
		path: "/open/v1/panorama-views/" + panorama.ID,
	})
	scoped, err := globalSearchNative(t, repo, ctx, reader, searchfixture.GlobalSearchInput{
		Query: panorama.Name, Categories: []string{searchfixture.SearchViews}, ProjectIDs: []string{project.ID},
	})
	must(t, err)
	assertSearchItemIDs(t, catalogSearchGroup(t, scoped, searchfixture.SearchViews), 0)

	request := searchfixture.GlobalSearchInput{
		Query: query, Categories: []string{searchfixture.SearchViews, searchfixture.SearchProjects}, Limit: 1,
		SpaceIDs: []string{project.SpaceID},
	}
	first, err := globalSearchNative(t, repo, ctx, reader, request)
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
	more, err := globalSearchNative(t, repo, ctx, reader, request)
	must(t, err)
	moreViews := catalogSearchGroup(t, more, searchfixture.SearchViews)
	if len(moreViews.Items) != 1 || moreViews.Items[0].ID == firstViews.Items[0].ID ||
		moreViews.Total == nil || *moreViews.Total != 4 {
		t.Fatalf("view cursor did not advance its own category: %+v", moreViews)
	}
	assertSearchItemIDs(t, catalogSearchGroup(t, more, searchfixture.SearchProjects), 1, project.ID)

	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForAPITest(t, admin), project.SpaceID, reader.MemberID))
	assertSearchItemIDs(t, views(reader, panorama.Name), 0)
	assertSearchItemIDs(t, views(reader, shared.Name), 1, shared.ID)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	assertSearchItemIDs(t, views(reader, restricted.Name), 0)
	assertSearchItemIDs(t, views(admin, restricted.Name), 1, restricted.ID)

	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, shared.LifecycleRevision))
	assertSearchItemIDs(t, views(reader, shared.Name), 0)
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, projectViewTombstoneRevisionFixture(t, repo, admin, project.ID, shared.ID))
	must(t, err)
	assertSearchItemIDs(t, views(reader, shared.Name), 1, shared.ID)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID))
	assertSearchItemIDs(t, views(reader, private.Name), 0)
	assertSearchItemIDs(t, searchCatalogTitle(t, repo, reader, searchfixture.SearchProjects, project.Name), 0)
}

func TestGlobalSearchCatalogChartsFollowOwnerAndApplicationAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	project := newSearchAcceptanceProject(t, repo, admin, "指标目录所属项目", projectfixture.SampleDefinition())
	source := newSearchAcceptanceProject(t, repo, admin, "指标目录其他来源", projectfixture.SampleDefinition())
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), project.SpaceID, reader.MemberID, "member")
	must(t, err)
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "指标公开视图", TypeID: "bug", Visibility: "shared", Mode: "metrics",
	})
	must(t, err)
	panorama, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "指标全景视图", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}, {ProjectID: source.ID, TypeID: "bug"}},
	})
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{ProjectID: project.ID}, viewsmodel.MetricBoardInput{Name: "指标项目看板"})
	must(t, err)
	spaceBoard, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{SpaceID: project.SpaceID}, viewsmodel.MetricBoardInput{Name: "指标空间看板"})
	must(t, err)
	chartInput := func(name string) viewsmodel.MetricChartInput {
		return viewsmodel.MetricChartInput{Name: name, Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	}
	viewChart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, view.ID, chartInput("指标视图数量"))
	must(t, err)
	panoramaChart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), panorama.ID, chartInput("指标跨空间汇总"))
	must(t, err)
	boardChart, err := repo.Views.CreateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, viewsmodel.MetricBoardChartInput{
		MetricChartInput: chartInput("指标看板数量"),
		Source:           viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
	})
	must(t, err)
	assertCatalogSearchTitle(t, db, admin.TenantID, "", "chart", boardChart.ID, boardChart.Name)

	charts := func(actor testworld.Actor, title string) searchfixture.SearchGroup {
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

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "指标目录应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	for _, name := range []string{view.Name, panorama.Name} {
		assertSearchItemIDs(t, searchCatalogTitle(t, repo, app, searchfixture.SearchViews, name), 0)
	}
	projectApp := issueViewFixtureApp(t, repo, credential, []string{openplatformbiz.ApplicationScopeProjectsRead})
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
	for _, actor := range []testworld.Actor{reader, app} {
		result, err := globalSearchNative(t, repo, ctx, actor, searchfixture.GlobalSearchInput{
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
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, source.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 1, panoramaChart.ID)
	hidden := newSearchAcceptanceProject(t, repo, admin, "未发布到图表的隐藏来源", projectfixture.SampleDefinition())
	sources := []viewsmodel.PanoramaViewSource{
		{ProjectID: project.ID, TypeID: "bug"}, {ProjectID: source.ID, TypeID: "bug"}, {ProjectID: hidden.ID, TypeID: "bug"},
	}
	_, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), panorama.ID, viewsmodel.PanoramaViewEditInput{Revision: panorama.Revision, Sources: &sources})
	must(t, err)
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 1, panoramaChart.ID)

	wrongProject, err := globalSearchNative(t, repo, ctx, app, searchfixture.GlobalSearchInput{
		Query: boardChart.Name, Categories: []string{searchfixture.SearchCharts}, ProjectIDs: []string{source.ID},
	})
	must(t, err)
	assertSearchItemIDs(t, catalogSearchGroup(t, wrongProject, searchfixture.SearchCharts), 0)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, source.ID))
	assertSearchItemIDs(t, charts(app, panoramaChart.Name), 0)

	_, err = repo.Views.UpdateProjectViewAccess(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ViewAccessInput{
		Revision: view.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "restricted"},
	})
	must(t, err)
	assertSearchItemIDs(t, charts(reader, viewChart.Name), 0)
	assertSearchItemIDs(t, charts(app, viewChart.Name), 0)
	assertSearchItemIDs(t, charts(admin, viewChart.Name), 1, viewChart.ID)

	access, err := repo.Views.UpdateMetricBoardAccess(ctx, viewFixtureActor(t, admin), board.ID, viewsmodel.ViewAccessInput{
		Revision: board.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{
			Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}},
		},
	})
	must(t, err)
	assertSearchItemIDs(t, charts(reader, board.Name), 1, board.ID)
	assertSearchItemIDs(t, charts(reader, boardChart.Name), 1, boardChart.ID)
	assertSearchItemIDs(t, charts(app, board.Name), 0)
	assertSearchItemIDs(t, charts(app, boardChart.Name), 0)

	must(t, repo.Views.DeleteMetricBoard(ctx, viewFixtureActor(t, admin), board.ID, access.Revision))
	assertSearchItemIDs(t, charts(reader, board.Name), 0)
	assertSearchItemIDs(t, charts(admin, boardChart.Name), 0)
	_, err = repo.Views.RestoreMetricBoardFromRecycleBin(ctx, viewFixtureActor(t, admin), board.ID, access.Revision+1)
	must(t, err)
	assertSearchItemIDs(t, charts(reader, boardChart.Name), 1, boardChart.ID)
	must(t, repo.Views.DeleteMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, boardChart.ID, boardChart.Revision))
	assertSearchItemIDs(t, charts(reader, boardChart.Name), 0)
}
