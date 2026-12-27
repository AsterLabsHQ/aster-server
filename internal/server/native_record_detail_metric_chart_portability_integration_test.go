package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDetailMetricChartIDsStayLocalToTemplateAndTypeReuseTargetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	source, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "详情图表来源"})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[0].DetailMetricCharts = []configmodel.ProjectDetailMetricChart{{
		Key: "children", Name: "子项数量", Source: configmodel.ProjectDetailMetricSource{Kind: "hierarchy_children"},
		Query:   viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
	}}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), source.ID, definition)
	must(t, err)
	createAnchor := func(projectID, typeID string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: "详情页锚点"}, "")
		must(t, err)
		return record
	}
	chartFor := func(projectID, typeID string, anchor workitemmodel.Record) metricsfixture.MetricChart {
		t.Helper()
		charts, err := repo.Metrics.RecordDetailMetricCharts(ctx, viewFixtureMetricCaller(t, admin), projectID, anchor.ID)
		must(t, err)
		owner := metricsfixture.MetricChartOwner{Kind: "work_item_type_detail", ID: typeID, ProjectID: projectID}
		if len(charts) != 1 || charts[0].Owner != owner || !viewsmodel.ValidMetricChartID(charts[0].ID) ||
			!charts[0].Available || charts[0].Query != nil {
			t.Fatalf("unexpected detail chart metadata for %s: %+v", projectID, charts)
		}
		return charts[0]
	}
	anchor := createAnchor(source.ID, "bug")
	first := chartFor(source.ID, "bug", anchor)
	_, err = editViewFixtureDefinition(t, ctx, repo, admin, source.ID, func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Types {
			if definition.Types[i].ID == "bug" {
				definition.Types[i].DetailMetricCharts[0].Name = "当前直接子项"
			}
		}
	})
	must(t, err)
	released := chartFor(source.ID, "bug", anchor)
	if released.ID != first.ID || released.Revision <= first.Revision || released.Name != "当前直接子项" {
		t.Fatalf("publication changed chart identity or ignored new settings: %+v / %+v", first, released)
	}
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "可复制详情图表模板"})
	must(t, err)
	templateProject, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "模板实例", SpaceID: source.SpaceID,
		TemplateID: template.ID, TemplateRevision: template.Revision})
	must(t, err)
	templateAnchor := createAnchor(templateProject.ID, "bug")
	templateChart := chartFor(templateProject.ID, "bug", templateAnchor)
	if templateChart.ID == first.ID || templateChart.Name != released.Name {
		t.Fatalf("template duplicated source identity or missed its configuration: %+v", templateChart)
	}
	_, err = repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, admin), templateProject.ID, templateAnchor.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")

	newTarget, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "复用实例", SpaceID: source.SpaceID})
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForAPITest(t, admin), newTarget.ID, configmodel.CreateWorkItemTypeReuseInput{SourceProjectID: source.ID, SourceTypeID: "bug"})
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE work_item_type_reuses SET next_attempt_at=clock_timestamp()
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`, admin.TenantID, newTarget.ID, link.ID)
	must(t, err)
	ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if !ran {
		t.Fatal("no due reuse was processed")
	}
	links, err := repo.Definition.WorkItemTypeReuses(ctx, definitionActorForAPITest(t, admin), newTarget.ID)
	must(t, err)
	linkIndex := slices.IndexFunc(links, func(candidate configmodel.WorkItemTypeReuse) bool { return candidate.ID == link.ID })
	if linkIndex < 0 {
		t.Fatalf("missing target for reuse %s", link.ID)
	}
	link = links[linkIndex]
	if link.State != "active" || link.SourceRevision == 0 || link.TargetTypeID == "" {
		t.Fatalf("work-item type reuse did not apply detail configuration: %+v", link)
	}
	reused := chartFor(newTarget.ID, link.TargetTypeID, createAnchor(newTarget.ID, link.TargetTypeID))
	if reused.ID == first.ID || reused.ID == templateChart.ID || reused.Name != released.Name {
		t.Fatalf("type reuse did not allocate a separate runtime chart identity: %+v", reused)
	}
}
