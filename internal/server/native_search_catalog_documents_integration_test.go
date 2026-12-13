package server_test

import (
	"database/sql"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func assertCatalogSearchTitle(t *testing.T, db *sql.DB, tenantID, projectID, kind, objectID, expected string) {
	t.Helper()
	var indexed string
	must(t, db.QueryRowContext(t.Context(), `SELECT COALESCE((SELECT content FROM search_documents
		WHERE (tenant_id,object_kind,object_id,fragment_kind,fragment_id)=($1,$2,$3,'title','')
		AND project_id IS NOT DISTINCT FROM NULLIF($4,'')), '')`, tenantID, kind, objectID, projectID).Scan(&indexed))
	if indexed != expected {
		t.Fatalf("indexed %s title for %s = %q, want %q", kind, objectID, indexed, expected)
	}
}

func TestCatalogSearchDocumentsTrackTitlesAndLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "搜索项目"})
	must(t, err)
	assertTitle := func(projectID, kind, objectID, expected string) {
		t.Helper()
		assertCatalogSearchTitle(t, db, admin.TenantID, projectID, kind, objectID, expected)
	}
	assertTitle(project.ID, "project", project.ID, project.Name)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, projectfixture.SampleDefinition())
	must(t, err)

	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "我的事项", Mode: "list", TypeID: "bug", Visibility: "private",
	})
	must(t, err)
	assertTitle(project.ID, "view", view.ID, view.Name)
	editView := view.ViewInput
	editView.Name = "事项速查"
	view, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: editView, Revision: view.SettingsRevision})
	must(t, err)
	assertTitle(project.ID, "view", view.ID, view.Name)
	_, err = db.ExecContext(ctx, `ALTER TABLE search_documents ADD CONSTRAINT reject_test_view_title
		CHECK (content <> '拒绝索引的标题') NOT VALID`)
	must(t, err)
	blocked := view.ViewInput
	blocked.Name = "拒绝索引的标题"
	if _, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: blocked, Revision: view.SettingsRevision}); err == nil {
		t.Fatal("view rename committed after the search title write failed")
	}
	current, err := newTestViewsReader(t, db, repo).View(ctx, admin, project.ID, view.ID)
	must(t, err)
	if current.Name != view.Name || current.SettingsRevision != view.SettingsRevision {
		t.Fatalf("index failure left a partially updated view: %+v", current)
	}
	assertTitle(project.ID, "view", view.ID, view.Name)
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, view.LifecycleRevision))
	assertTitle(project.ID, "view", view.ID, "")
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, view.ID, projectViewTombstoneRevisionFixture(t, repo, admin, project.ID, view.ID))
	must(t, err)
	assertTitle(project.ID, "view", view.ID, view.Name)

	panoramaInput := viewsmodel.PanoramaViewInput{
		Name: "空间全景", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	}
	panorama, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), panoramaInput)
	must(t, err)
	assertTitle("", "view", panorama.ID, panorama.Name)
	panoramaName := "全景速查"
	panorama, err = repo.Views.UpdatePanoramaView(ctx, viewFixtureActor(t, admin), panorama.ID, viewsmodel.PanoramaViewEditInput{Revision: panorama.Revision, Name: &panoramaName})
	must(t, err)
	assertTitle("", "view", panorama.ID, panorama.Name)
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, admin), panorama.ID, panorama.Revision))
	assertTitle("", "view", panorama.ID, "")
	panoramaRecycle, err := repo.Views.PanoramaViewRecycleBin(ctx, viewFixtureActor(t, admin), project.SpaceID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(panoramaRecycle.Items) != 1 || panoramaRecycle.Items[0].ID != panorama.ID ||
		!viewsmodel.ValidPanoramaRecycleRevision(panoramaRecycle.Items[0].Revision) {
		t.Fatalf("deleted panorama is missing from recycle bin: %+v", panoramaRecycle)
	}
	_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.SpaceID, panorama.ID, panoramaRecycle.Items[0].Revision)
	must(t, err)
	assertTitle("", "view", panorama.ID, panorama.Name)

	board, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{ProjectID: project.ID},
		viewsmodel.MetricBoardInput{Name: "项目度量"})
	must(t, err)
	assertTitle(project.ID, "dashboard", board.ID, board.Name)
	board, err = repo.Views.UpdateMetricBoard(ctx, viewFixtureActor(t, admin), board.ID, viewsmodel.MetricBoardInput{Name: "交付看板", Revision: board.Revision})
	must(t, err)
	assertTitle(project.ID, "dashboard", board.ID, board.Name)

	chartInput := viewsmodel.MetricBoardChartInput{
		MetricChartInput: viewsmodel.MetricChartInput{Name: "交付数量", Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}},
		Source: viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
	}
	chart, err := repo.Views.CreateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, chartInput)
	must(t, err)
	assertTitle("", "chart", chart.ID, chart.Name)
	chartInput.Name, chartInput.Revision = "交付总数", chart.Revision
	chart, err = repo.Views.UpdateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, chart.ID, chartInput)
	must(t, err)
	assertTitle("", "chart", chart.ID, chart.Name)
	must(t, repo.Views.DeleteMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, chart.ID, chart.Revision))
	assertTitle("", "chart", chart.ID, "")
	must(t, repo.Views.DeleteMetricBoard(ctx, viewFixtureActor(t, admin), board.ID, board.Revision))
	assertTitle(project.ID, "dashboard", board.ID, "")
	_, err = repo.Views.RestoreMetricBoardFromRecycleBin(ctx, viewFixtureActor(t, admin), board.ID, board.Revision+1)
	must(t, err)
	assertTitle(project.ID, "dashboard", board.ID, board.Name)
	_, err = repo.Views.RestoreMetricBoardChartFromRecycleBin(ctx, viewFixtureActor(t, admin), board.ID, chart.ID, chart.Revision+1)
	must(t, err)
	assertTitle("", "chart", chart.ID, chart.Name)

	empty, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "生命周期搜索项目"})
	must(t, err)
	assertTitle(empty.ID, "project", empty.ID, empty.Name)
	deleted, err := repo.Definition.DeleteProject(ctx, definitionActorForAPITest(t, admin), empty.ID, empty.LifecycleRevision)
	must(t, err)
	assertTitle(empty.ID, "project", empty.ID, "")
	_, err = repo.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForAPITest(t, admin), empty.ID, deleted.Revision)
	must(t, err)
	assertTitle(empty.ID, "project", empty.ID, empty.Name)
}
