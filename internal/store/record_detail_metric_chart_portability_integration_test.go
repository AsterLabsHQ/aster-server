package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestDetailMetricChartIDsStayLocalToTemplateAndTypeReuseTargetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	source, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "详情图表来源"})
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Types[0].DetailMetricCharts = []store.ProjectDetailMetricChart{{
		Key: "children", Name: "子项数量", Source: store.ProjectDetailMetricSource{Kind: "hierarchy_children"},
		Query:   store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		Display: store.MetricChartDisplay{Type: "indicator"},
	}}
	_, err = publishProjectDefinition(ctx, repo, admin, source.ID, definition)
	must(t, err)
	createAnchor := func(projectID, typeID string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: typeID, Title: "详情页锚点"}, "")
		must(t, err)
		return record
	}
	chartFor := func(projectID, typeID string, anchor store.Record) metricsfixture.MetricChart {
		t.Helper()
		charts, err := recordDetailMetricCharts(repo, ctx, admin, projectID, anchor.ID)
		must(t, err)
		owner := metricsfixture.MetricChartOwner{Kind: "work_item_type_detail", ID: typeID, ProjectID: projectID}
		if len(charts) != 1 || charts[0].Owner != owner || !store.ValidMetricChartID(charts[0].ID) ||
			!charts[0].Available || charts[0].Query != nil {
			t.Fatalf("unexpected detail chart metadata for %s: %+v", projectID, charts)
		}
		return charts[0]
	}
	anchor := createAnchor(source.ID, "bug")
	first := chartFor(source.ID, "bug", anchor)
	_, err = editProjectDefinition(ctx, repo, admin, source.ID, func(definition *store.ProjectDefinition) {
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
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{ProjectID: source.ID, Name: "可复制详情图表模板"})
	must(t, err)
	templateProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "模板实例", SpaceID: source.SpaceID,
		TemplateID: template.ID, TemplateRevision: template.Revision})
	must(t, err)
	templateAnchor := createAnchor(templateProject.ID, "bug")
	templateChart := chartFor(templateProject.ID, "bug", templateAnchor)
	if templateChart.ID == first.ID || templateChart.Name != released.Name {
		t.Fatalf("template duplicated source identity or missed its configuration: %+v", templateChart)
	}
	_, err = queryRecordDetailMetricChart(repo, ctx, admin, templateProject.ID, templateAnchor.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")

	newTarget, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "复用实例", SpaceID: source.SpaceID})
	must(t, err)
	link, err := definitionServiceForTest(repo).CreateWorkItemTypeReuse(ctx, definitionActorForTest(admin), newTarget.ID, store.CreateWorkItemTypeReuseInput{SourceProjectID: source.ID, SourceTypeID: "bug"})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, admin, newTarget.ID, link.ID)
	if link.State != "active" || link.SourceRevision == 0 || link.TargetTypeID == "" {
		t.Fatalf("work-item type reuse did not apply detail configuration: %+v", link)
	}
	reused := chartFor(newTarget.ID, link.TargetTypeID, createAnchor(newTarget.ID, link.TargetTypeID))
	if reused.ID == first.ID || reused.ID == templateChart.ID || reused.Name != released.Name {
		t.Fatalf("type reuse did not allocate a separate runtime chart identity: %+v", reused)
	}
}
