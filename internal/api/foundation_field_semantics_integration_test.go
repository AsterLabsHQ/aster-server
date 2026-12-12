package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/panoramafixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

// Publish all versions through the configuration commands. Two independent
// projects share labels, but have distinct field and option IDs.
func TestFoundationSavedFieldSemanticsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor, subject, caller := viewFixtureActor(t, owner), viewFixtureSubject(t, owner), viewFixtureMetricCaller(t, owner)
	createProject := func(prefix string) definitionkit.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), prefix+"项目空间")
		must(t, err)
		template := publishViewFixtureTemplate(t, repo, owner, space.ID, configmodel.ProjectDefinition{
			Revision: 1, Types: []configmodel.ProjectWorkItemType{{
				ID: "work", Key: "work", Name: "工作项", FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: prefix + "-time"}, {FieldID: prefix + "-state"},
				},
			}},
			Fields: []configmodel.ProjectField{
				{ID: prefix + "-time", Key: "hours", Name: "工时", Kind: "number"},
				{ID: prefix + "-state", Key: "state", Name: "状态选项", Kind: "select", Options: []configmodel.Option{
					{ID: prefix + "-ready", Label: "已排期"}, {ID: prefix + "-other", Label: "待确认"},
				}},
			},
		})
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: prefix, SpaceID: space.ID}, template)
		must(t, err)
		return project
	}
	first, second := createProject("first"), createProject("second")
	create := func(p definitionkit.Project, title, key, number, choice string) string {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, p.ID, workitemkit.CreateWorkItemInput{TypeID: "work", Title: title, Values: map[string]json.RawMessage{
			key: json.RawMessage(number), p.Name + "-state": json.RawMessage(`"` + p.Name + "-" + choice + `"`),
		}}, "")
		must(t, err)
		return record.ID
	}
	a := create(first, "A", "first-time", "7", "ready")
	b := create(first, "B", "first-time", "101", "other")
	c := create(second, "C", "second-time", "5", "ready")
	ready := &viewskit.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"已排期"`)}
	input := viewskit.PanoramaViewInput{
		Name: "已排期工时", SpaceID: first.SpaceID, Visibility: "shared", Sort: "title_asc",
		Columns:           []viewskit.PanoramaViewColumn{{ID: "effort", Name: "工时"}, {ID: "phase", Name: "阶段"}},
		DefaultOperations: &viewskit.PanoramaViewOperations{Filter: ready},
	}
	for _, p := range []definitionkit.Project{first, second} {
		input.Sources = append(input.Sources, viewskit.PanoramaViewSource{ProjectID: p.ID, TypeID: "work"})
		for i, suffix := range []string{"-time", "-state"} {
			input.Columns[i].Mappings = append(input.Columns[i].Mappings, viewskit.PanoramaViewColumnMapping{ProjectID: p.ID, TypeID: "work", FieldID: p.Name + suffix})
		}
	}
	view, err := repo.Views.CreatePanoramaView(ctx, actor, input)
	must(t, err)
	chartInput := viewskit.MetricChartInput{Name: "工时汇总", Display: viewskit.MetricChartDisplay{Type: "table"}, Query: viewskit.PanoramaMetricQueryInput{
		Filter: ready, Measures: []viewskit.PanoramaMetricMeasure{{ID: "sum", Operation: "sum", ColumnID: "effort"}},
	}}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, actor, view.ID, chartInput)
	must(t, err)
	conditionalInput := viewskit.MetricChartInput{Name: "条件汇总", Display: viewskit.MetricChartDisplay{Type: "table"}, Query: viewskit.PanoramaMetricQueryInput{
		Measures: []viewskit.PanoramaMetricMeasure{{ID: "sum", Operation: "sum", ColumnID: "effort", Filter: ready}},
	}}
	conditional, err := repo.Views.CreatePanoramaMetricChart(ctx, actor, view.ID, conditionalInput)
	must(t, err)
	checkSum := func(chartID, expected string) {
		t.Helper()
		metric, err := repo.Metrics.QueryPanoramaMetricChart(ctx, caller, view.ID, chartID)
		must(t, err)
		if len(metric.Buckets) != 1 || metric.Buckets[0].Values["sum"] == nil {
			t.Fatalf("no sum in %+v", metric.Buckets)
		}
		if actual := *metric.Buckets[0].Values["sum"]; actual != expected {
			t.Errorf("saved chart sum %s, want %s", actual, expected)
		}
	}
	checkRows := func(query panoramafixture.ViewQueryInput, expected ...string) panoramafixture.ViewPage {
		t.Helper()
		page, err := repo.Panorama.QueryPanoramaView(ctx, subject, view.ID, query)
		must(t, err)
		var got []string
		for _, row := range page.Items {
			got = append(got, row.Record.ID)
		}
		if !slices.Equal(got, expected) {
			t.Errorf("rows %v, want %v", got, expected)
		}
		return page
	}
	checkSum(chart.ID, "12")
	checkSum(conditional.ID, "12")
	checkRows(panoramafixture.ViewQueryInput{}, a, c)

	// Swap the two display names. A lookup by the old label would now
	// select B instead of A. Ad hoc filtering still uses current labels.
	edit := func(fn func(*configmodel.ProjectDefinition)) {
		t.Helper()
		_, err := editViewFixtureDefinition(t, ctx, repo, owner, first.ID, fn)
		must(t, err)
	}
	edit(func(d *configmodel.ProjectDefinition) {
		for _, f := range d.Fields {
			if f.ID == "first-state" {
				f.Options[0].Label, f.Options[1].Label = f.Options[1].Label, f.Options[0].Label
			}
		}
	})
	checkRows(panoramafixture.ViewQueryInput{}, a, c)
	checkRows(panoramafixture.ViewQueryInput{Filter: ready}, b, c)
	checkSum(chart.ID, "12")
	checkSum(conditional.ID, "12")

	// Retire hours, publish independently, then reuse its key for expenses.
	edit(func(d *configmodel.ProjectDefinition) {
		d.Fields = slices.DeleteFunc(d.Fields, func(f configmodel.ProjectField) bool { return f.ID == "first-time" })
		d.Types[0].FieldBindings = slices.DeleteFunc(d.Types[0].FieldBindings, func(b configmodel.ProjectFieldBinding) bool { return b.FieldID == "first-time" })
	})
	assertUnavailable := func() {
		t.Helper()
		detail, err := repo.Views.PanoramaMetricChart(ctx, actor, view.ID, chart.ID)
		must(t, err)
		if detail.Available || detail.Query != nil || detail.Display != nil {
			t.Errorf("invalid field binding remained available: %+v", detail)
		}
		_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, caller, view.ID, chart.ID)
		requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	}
	assertUnavailable()
	edit(func(d *configmodel.ProjectDefinition) {
		d.Fields = append(d.Fields, configmodel.ProjectField{ID: "cost", Key: "hours", Name: "费用", Kind: "number"})
		d.Types[0].FieldBindings = append(d.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "cost"})
	})
	expense := create(first, "D", "cost", "999", "ready")
	assertUnavailable()
	rows := checkRows(panoramafixture.ViewQueryInput{}, a, c, expense)
	for _, row := range rows.Items {
		if row.Record.ID == expense && row.DisplayValues["effort"] != "" {
			t.Fatalf("expense exposed as effort: %+v", row)
		}
	}
	// A deliberate change to the view must not re-interpret a saved report.
	current, err := repo.Views.PanoramaView(ctx, actor, view.ID)
	must(t, err)
	columns := current.Columns
	columns[0].Name = "费用"
	columns[0].Mappings = []viewskit.PanoramaViewColumnMapping{{ProjectID: first.ID, TypeID: "work", FieldID: "cost"}}
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, view.ID, viewskit.PanoramaViewEditInput{Revision: current.Revision, Columns: &columns})
	must(t, err)
	assertUnavailable()
	chartInput.Name = "费用汇总"
	chartInput.Query.Filter = nil
	chartInput.Revision = chart.Revision
	_, err = repo.Views.UpdatePanoramaMetricChart(ctx, actor, view.ID, chart.ID, chartInput)
	must(t, err)
	checkSum(chart.ID, "999")
}
