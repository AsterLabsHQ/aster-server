package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectDetailMetricChartRegistryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "详情度量定义测试")
	must(t, err)
	const anchorTypeID = "parent"
	chart := store.ProjectDetailMetricChart{Key: "children", Name: "直属子项数量",
		Source:  store.ProjectDetailMetricSource{Kind: "hierarchy_children"},
		Query:   store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "total", Operation: "count"}}},
		Display: store.MetricChartDisplay{Type: "table"}}
	definition := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{{ID: anchorTypeID, Key: anchorTypeID,
		Name: "父工作项", DetailMetricCharts: []store.ProjectDetailMetricChart{chart}}}}
	version := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "详情度量项目", SpaceID: space.ID}, version.Revision)
	must(t, err)
	chartID := func(projectID, key string) string {
		t.Helper()
		var id string
		err := db.QueryRowContext(ctx, `SELECT id FROM project_type_detail_chart_ids
			WHERE (tenant_id,project_id,type_id,chart_key)=($1,$2,$3,$4)`, admin.TenantID, projectID, anchorTypeID, key).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ""
		}
		must(t, err)
		return id
	}
	created := chartID(project.ID, chart.Key)
	if !store.ValidMetricChartID(created) {
		t.Fatalf("initial definition did not allocate a UUIDv7 chart identity: %q", created)
	}
	other, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "同模板的独立项目", SpaceID: space.ID}, version.Revision)
	must(t, err)
	if separate := chartID(other.ID, chart.Key); !store.ValidMetricChartID(separate) || separate == created {
		t.Fatalf("chart identity was shared across projects: %q / %q", created, separate)
	}

	definition.Types[0].DetailMetricCharts = nil
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	chart.Name = "重新启用的子项计数"
	definition.Types[0].DetailMetricCharts = []store.ProjectDetailMetricChart{chart}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	if got := chartID(project.ID, chart.Key); got != created {
		t.Fatalf("republishing a chart key changed its association with the owning type: %q / %q", created, got)
	}

	pending := chart
	pending.Key = "pending"
	draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	draft.Configuration.Types[0].DetailMetricCharts = append(draft.Configuration.Types[0].DetailMetricCharts, pending)
	draft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	if got := chartID(project.ID, pending.Key); got != "" {
		t.Fatalf("draft edit allocated a live chart identity: %q", got)
	}
	publish := store.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	_, err = db.ExecContext(ctx, `ALTER TABLE project_type_detail_chart_ids ADD CONSTRAINT reject_test_pending_chart
		CHECK (chart_key <> 'pending') NOT VALID`)
	must(t, err)
	if _, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, publish); err == nil {
		t.Fatal("definition published without allocating its chart identity")
	}
	live, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if live.Revision != draft.BaseProjectRevision || chartID(project.ID, pending.Key) != "" {
		t.Fatalf("failed publication committed configuration or identity changes: %+v", live)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE project_type_detail_chart_ids DROP CONSTRAINT reject_test_pending_chart`)
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, publish)
	must(t, err)
	if got := chartID(project.ID, pending.Key); !store.ValidMetricChartID(got) {
		t.Fatalf("successful publication did not allocate the added chart identity: %q", got)
	}
}
