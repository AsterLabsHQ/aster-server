package store_test

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/store"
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
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "搜索项目"})
	must(t, err)
	assertTitle := func(projectID, kind, objectID, expected string) {
		t.Helper()
		assertCatalogSearchTitle(t, db, admin.TenantID, projectID, kind, objectID, expected)
	}
	assertTitle(project.ID, "project", project.ID, project.Name)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, sampleProjectDefinition())
	must(t, err)

	view, err := repo.CreateView(ctx, admin, project.ID, store.ViewInput{
		Name: "我的事项", Mode: "list", TypeID: "bug", Visibility: "private",
	})
	must(t, err)
	assertTitle(project.ID, "view", view.ID, view.Name)
	editView := view.ViewInput
	editView.Name = "事项速查"
	view, err = repo.UpdateView(ctx, admin, project.ID, view.ID, store.ProjectViewEditInput{ViewInput: editView, Revision: view.SettingsRevision})
	must(t, err)
	assertTitle(project.ID, "view", view.ID, view.Name)
	_, err = db.ExecContext(ctx, `ALTER TABLE search_documents ADD CONSTRAINT reject_test_view_title
		CHECK (content <> '拒绝索引的标题') NOT VALID`)
	must(t, err)
	blocked := view.ViewInput
	blocked.Name = "拒绝索引的标题"
	if _, err := repo.UpdateView(ctx, admin, project.ID, view.ID, store.ProjectViewEditInput{ViewInput: blocked, Revision: view.SettingsRevision}); err == nil {
		t.Fatal("view rename committed after the search title write failed")
	}
	current, err := newTestViewsReader(t, db, repo).View(ctx, admin, project.ID, view.ID)
	must(t, err)
	if current.Name != view.Name || current.SettingsRevision != view.SettingsRevision {
		t.Fatalf("index failure left a partially updated view: %+v", current)
	}
	assertTitle(project.ID, "view", view.ID, view.Name)
	must(t, repo.DeleteView(ctx, admin, project.ID, view.ID, view.LifecycleRevision))
	assertTitle(project.ID, "view", view.ID, "")
	_, err = repo.RestoreViewFromRecycleBin(ctx, admin, project.ID, view.ID, projectViewTombstoneRevisionFixture(t, repo, admin, project.ID, view.ID))
	must(t, err)
	assertTitle(project.ID, "view", view.ID, view.Name)

	panoramaInput := store.PanoramaViewInput{
		Name: "空间全景", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	}
	panorama, err := repo.CreatePanoramaView(ctx, admin, panoramaInput)
	must(t, err)
	assertTitle("", "view", panorama.ID, panorama.Name)
	panoramaName := "全景速查"
	panorama, err = repo.UpdatePanoramaView(ctx, admin, panorama.ID, store.PanoramaViewEditInput{Revision: panorama.Revision, Name: &panoramaName})
	must(t, err)
	assertTitle("", "view", panorama.ID, panorama.Name)
	must(t, repo.DeletePanoramaView(ctx, admin, panorama.ID, panorama.Revision))
	assertTitle("", "view", panorama.ID, "")
	panoramaRecycle, err := repo.PanoramaViewRecycleBin(ctx, admin, project.SpaceID, store.RecordPageQuery{})
	must(t, err)
	if len(panoramaRecycle.Items) != 1 || panoramaRecycle.Items[0].ID != panorama.ID ||
		!store.ValidPanoramaRecycleRevision(panoramaRecycle.Items[0].Revision) {
		t.Fatalf("deleted panorama is missing from recycle bin: %+v", panoramaRecycle)
	}
	_, err = repo.RestorePanoramaViewFromRecycleBin(ctx, admin, project.SpaceID, panorama.ID, panoramaRecycle.Items[0].Revision)
	must(t, err)
	assertTitle("", "view", panorama.ID, panorama.Name)

	board, err := repo.CreateMetricBoard(ctx, admin, store.MetricBoardScope{ProjectID: project.ID},
		store.MetricBoardInput{Name: "项目度量"})
	must(t, err)
	assertTitle(project.ID, "dashboard", board.ID, board.Name)
	board, err = repo.UpdateMetricBoard(ctx, admin, board.ID, store.MetricBoardInput{Name: "交付看板", Revision: board.Revision})
	must(t, err)
	assertTitle(project.ID, "dashboard", board.ID, board.Name)

	chartInput := store.MetricBoardChartInput{
		MetricChartInput: store.MetricChartInput{Name: "交付数量", Display: store.MetricChartDisplay{Type: "indicator"},
			Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}},
		Source: store.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
	}
	chart, err := repo.CreateMetricBoardChart(ctx, admin, board.ID, chartInput)
	must(t, err)
	assertTitle("", "chart", chart.ID, chart.Name)
	chartInput.Name, chartInput.Revision = "交付总数", chart.Revision
	chart, err = repo.UpdateMetricBoardChart(ctx, admin, board.ID, chart.ID, chartInput)
	must(t, err)
	assertTitle("", "chart", chart.ID, chart.Name)
	must(t, repo.DeleteMetricBoardChart(ctx, admin, board.ID, chart.ID, chart.Revision))
	assertTitle("", "chart", chart.ID, "")
	must(t, repo.DeleteMetricBoard(ctx, admin, board.ID, board.Revision))
	assertTitle(project.ID, "dashboard", board.ID, "")
	_, err = repo.RestoreMetricBoardFromRecycleBin(ctx, admin, board.ID, board.Revision+1)
	must(t, err)
	assertTitle(project.ID, "dashboard", board.ID, board.Name)
	_, err = repo.RestoreMetricBoardChartFromRecycleBin(ctx, admin, board.ID, chart.ID, chart.Revision+1)
	must(t, err)
	assertTitle("", "chart", chart.ID, chart.Name)

	empty, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "生命周期搜索项目"})
	must(t, err)
	assertTitle(empty.ID, "project", empty.ID, empty.Name)
	deleted, err := repo.DeleteProject(ctx, admin, empty.ID, empty.LifecycleRevision)
	must(t, err)
	assertTitle(empty.ID, "project", empty.ID, "")
	_, err = repo.RestoreProjectFromRecycleBin(ctx, admin, empty.ID, deleted.Revision)
	must(t, err)
	assertTitle(empty.ID, "project", empty.ID, empty.Name)
}
