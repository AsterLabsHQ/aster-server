package server_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectDetailMetricChartRegistryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "详情度量定义测试")
	must(t, err)
	const anchorTypeID = "parent"
	chart := configmodel.ProjectDetailMetricChart{Key: "children", Name: "直属子项数量",
		Source:  configmodel.ProjectDetailMetricSource{Kind: "hierarchy_children"},
		Query:   viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "total", Operation: "count"}}},
		Display: viewsmodel.MetricChartDisplay{Type: "table"}}
	definition := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: anchorTypeID, Key: anchorTypeID,
		Name: "父工作项", DetailMetricCharts: []configmodel.ProjectDetailMetricChart{chart}}}}
	version := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "详情度量项目", SpaceID: space.ID}, version)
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
	if !viewsmodel.ValidMetricChartID(created) {
		t.Fatalf("initial definition did not allocate a UUIDv7 chart identity: %q", created)
	}
	other, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "同模板的独立项目", SpaceID: space.ID}, version)
	must(t, err)
	if separate := chartID(other.ID, chart.Key); !viewsmodel.ValidMetricChartID(separate) || separate == created {
		t.Fatalf("chart identity was shared across projects: %q / %q", created, separate)
	}

	definition.Types[0].DetailMetricCharts = nil
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	chart.Name = "重新启用的子项计数"
	definition.Types[0].DetailMetricCharts = []configmodel.ProjectDetailMetricChart{chart}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	if got := chartID(project.ID, chart.Key); got != created {
		t.Fatalf("republishing a chart key changed its association with the owning type: %q / %q", created, got)
	}

	pending := chart
	pending.Key = "pending"
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Configuration.Types[0].DetailMetricCharts = append(draft.Configuration.Types[0].DetailMetricCharts, pending)
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	if got := chartID(project.ID, pending.Key); got != "" {
		t.Fatalf("draft edit allocated a live chart identity: %q", got)
	}
	publish := configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}
	_, err = db.ExecContext(ctx, `ALTER TABLE project_type_detail_chart_ids ADD CONSTRAINT reject_test_pending_chart
		CHECK (chart_key <> 'pending') NOT VALID`)
	must(t, err)
	if _, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, publish); err == nil {
		t.Fatal("definition published without allocating its chart identity")
	}
	live, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if live.Revision != draft.BaseProjectRevision || chartID(project.ID, pending.Key) != "" {
		t.Fatalf("failed publication committed configuration or identity changes: %+v", live)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE project_type_detail_chart_ids DROP CONSTRAINT reject_test_pending_chart`)
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID, publish)
	must(t, err)
	if got := chartID(project.ID, pending.Key); !viewsmodel.ValidMetricChartID(got) {
		t.Fatalf("successful publication did not allocate the added chart identity: %q", got)
	}
}
