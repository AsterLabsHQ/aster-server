package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/panoramafixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

// Publish all versions through the configuration commands. Two independent
// projects share labels, but have distinct field and option IDs.
func TestFoundationSavedFieldSemanticsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor, subject, caller := viewFixtureActor(t, owner), viewFixtureSubject(t, owner), viewFixtureMetricCaller(t, owner)
	createProject := func(prefix string) definitioncontract.Project {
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
					{ID: prefix + "-spare", Label: "待分配"},
				}},
			},
		})
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: prefix, SpaceID: space.ID}, template)
		must(t, err)
		return project
	}
	first, second := createProject("first"), createProject("second")
	create := func(p definitioncontract.Project, title, key, number, choice string) string {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, p.ID, workitemcontract.CreateWorkItemInput{TypeID: "work", Title: title, Values: map[string]json.RawMessage{
			key: json.RawMessage(number), p.Name + "-state": json.RawMessage(`"` + p.Name + "-" + choice + `"`),
		}}, "")
		must(t, err)
		return record.ID
	}
	a := create(first, "A", "first-time", "7", "ready")
	b := create(first, "B", "first-time", "101", "other")
	c := create(second, "C", "second-time", "5", "ready")
	ready := &viewscontract.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"已排期"`)}
	input := viewscontract.PanoramaViewInput{
		Name: "已排期工时", SpaceID: first.SpaceID, Visibility: "shared", Sort: "title_asc",
		Columns:           []viewscontract.PanoramaViewColumn{{ID: "effort", Name: "工时"}, {ID: "phase", Name: "阶段"}},
		DefaultOperations: &viewscontract.PanoramaViewOperations{Filter: ready},
	}
	for _, p := range []definitioncontract.Project{first, second} {
		input.Sources = append(input.Sources, viewscontract.PanoramaViewSource{ProjectID: p.ID, TypeID: "work"})
		for i, suffix := range []string{"-time", "-state"} {
			input.Columns[i].Mappings = append(input.Columns[i].Mappings, viewscontract.PanoramaViewColumnMapping{ProjectID: p.ID, TypeID: "work", FieldID: p.Name + suffix})
		}
	}
	view, err := repo.Views.CreatePanoramaView(ctx, actor, input)
	must(t, err)
	chartInput := viewscontract.MetricChartInput{Name: "工时汇总", Display: viewscontract.MetricChartDisplay{Type: "table"}, Query: viewscontract.PanoramaMetricQueryInput{
		Filter: ready, Measures: []viewscontract.PanoramaMetricMeasure{{ID: "sum", Operation: "sum", ColumnID: "effort"}},
	}}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, actor, view.ID, chartInput)
	must(t, err)
	conditionalInput := viewscontract.MetricChartInput{Name: "条件汇总", Display: viewscontract.MetricChartDisplay{Type: "table"}, Query: viewscontract.PanoramaMetricQueryInput{
		Measures: []viewscontract.PanoramaMetricMeasure{{ID: "sum", Operation: "sum", ColumnID: "effort", Filter: ready}},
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
	// Test both ways a board can reference the same records. A panorama
	// source inherits the saved view filter. Explicit mappings use the chart's.
	board, err := repo.Views.CreateMetricBoard(ctx, actor, viewscontract.MetricBoardScope{ProjectID: first.ID}, viewscontract.MetricBoardInput{Name: "工时"})
	must(t, err)
	inheritedInput := chartInput
	inheritedInput.Query.Filter = nil
	inheritedChart, err := repo.Views.CreateMetricBoardChart(ctx, actor, board.ID, viewscontract.MetricBoardChartInput{
		MetricChartInput: inheritedInput, Source: viewscontract.MetricBoardChartSource{Kind: "panorama_view", ViewID: view.ID},
	})
	must(t, err)
	directChart, err := repo.Views.CreateMetricBoardChart(ctx, actor, board.ID, viewscontract.MetricBoardChartInput{
		MetricChartInput: chartInput, Source: viewscontract.MetricBoardChartSource{Kind: "cross_project", Sources: input.Sources, Columns: input.Columns},
	})
	must(t, err)
	checkBoards := func() {
		t.Helper()
		for _, saved := range []viewscontract.MetricBoardChart{inheritedChart, directChart} {
			result, err := repo.Metrics.QueryMetricBoardChart(ctx, caller, board.ID, saved.ID)
			must(t, err)
			if len(result.Buckets) != 1 || result.Buckets[0].Values["sum"] == nil || *result.Buckets[0].Values["sum"] != "12" {
				t.Fatalf("board data source %s changed semantics: %+v", saved.Source.Kind, result.Buckets)
			}
		}
	}
	ref := viewscontract.MetricChartRef{Kind: "panorama_view", ViewID: view.ID, ChartID: chart.ID}
	checkExport := func() {
		t.Helper()
		export, err := repo.Metrics.ExportMetricChartCSV(ctx, caller, ref)
		must(t, err)
		if export.Count != 1 || string(export.CSV) != "row_count,metric:sum\n2,12\n" {
			t.Fatalf("saved CSV has changed semantics: %q", export.CSV)
		}
	}
	// Persist a second view whose default depends on the field being retired.
	filteredInput := input
	filteredInput.Name = "工时非空"
	filteredInput.DefaultOperations = &viewscontract.PanoramaViewOperations{Filter: &viewscontract.RecordQueryFilter{FieldID: "effort", Operator: "is_set"}}
	filtered, err := repo.Views.CreatePanoramaView(ctx, actor, filteredInput)
	must(t, err)
	native := input
	native.Name = "来源限定工时"
	native.Sources = slices.Clone(input.Sources)
	native.Sources[1].Filter = &viewscontract.RecordQueryFilter{FieldID: "second-time", Operator: "is_set"}
	nativeView, err := repo.Views.CreatePanoramaView(ctx, actor, native)
	must(t, err)
	nativeChart, err := repo.Views.CreatePanoramaMetricChart(ctx, actor, nativeView.ID, chartInput)
	must(t, err)
	baseline, err := repo.Metrics.QueryPanoramaMetricChart(ctx, caller, nativeView.ID, nativeChart.ID)
	must(t, err)
	if len(baseline.Buckets) != 1 || baseline.Buckets[0].Values["sum"] == nil || *baseline.Buckets[0].Values["sum"] != "12" {
		t.Fatalf("unusable native filter fixture: %+v", baseline.Buckets)
	}
	checkSum(chart.ID, "12")
	checkSum(conditional.ID, "12")
	checkRows(panoramafixture.ViewQueryInput{}, a, c)
	checkExport()
	checkBoards()
	hidden := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), first.SpaceID, hidden.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), first.ID, hidden.MemberID, "viewer")
	must(t, err)
	checkRestricted := func() {
		t.Helper()
		restrictedView, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, hidden), view.ID)
		must(t, err)
		restrictedChart, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, hidden), view.ID, chart.ID)
		must(t, err)
		if restrictedView.DefaultOperations != nil || len(restrictedView.Columns) != 2 || restrictedView.Columns[0].Unavailable ||
			restrictedChart.Query != nil || !restrictedChart.Available {
			t.Fatalf("hidden project changed reader metadata: %+v %+v", restrictedView, restrictedChart)
		}
		metric, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, hidden), view.ID, chart.ID)
		must(t, err)
		if len(metric.Buckets) != 1 || metric.Buckets[0].Values["sum"] == nil || *metric.Buckets[0].Values["sum"] != "7" {
			t.Fatalf("hidden project changed the visible total: %+v", metric.Buckets)
		}
	}
	checkRestricted()
	partial := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), first.SpaceID, partial.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, partial.MemberID, "viewer")
	must(t, err)
	sharedInput := input
	sharedInput.Name = "局部编辑"
	sharedInput.Access = &viewscontract.ViewAccessSettings{Mode: "space", Grants: []viewscontract.ViewAccessGrant{{MemberID: partial.MemberID, Role: "collaborator"}}}
	shared, err := repo.Views.CreatePanoramaView(ctx, actor, sharedInput)
	must(t, err)
	snapInput := chartInput
	snapInput.Name, snapInput.UpdateMode = "绑定快照", "snapshot"
	snapChart, err := repo.Views.CreatePanoramaMetricChart(ctx, actor, view.ID, snapInput)
	must(t, err)
	snapRef := viewscontract.MetricChartRef{Kind: "panorama_view", ViewID: view.ID, ChartID: snapChart.ID}

	// Swap the two display names. A lookup by the old label would now
	// select B instead of A. Ad hoc filtering still uses current labels.
	edit := func(projectID string, fn func(*configmodel.ProjectDefinition)) {
		t.Helper()
		_, err := editViewFixtureDefinition(t, ctx, repo, owner, projectID, fn)
		must(t, err)
	}
	edit(first.ID, func(d *configmodel.ProjectDefinition) {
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

	// An editor who sees only the second project must never erase the
	// bindings of the first when adding a sort or rebinding visible operands.
	editor := viewFixtureActor(t, partial)
	projected, err := repo.Views.PanoramaView(ctx, editor, shared.ID)
	must(t, err)
	if !projected.CanEdit || len(projected.Sources) != 1 || projected.Sources[0].ProjectID != second.ID || projected.DefaultOperations == nil {
		t.Fatalf("partial editor should only see project two: %+v", projected)
	}
	settings := *input.DefaultOperations
	settings.SortColumnID = "effort"
	for _, rebind := range []bool{false, true} {
		projected, err = repo.Views.UpdatePanoramaView(ctx, editor, shared.ID, viewscontract.PanoramaViewEditInput{Revision: projected.Revision, DefaultOperations: &settings, RebindFields: rebind})
		must(t, err)
		ownerPage, err := repo.Panorama.QueryPanoramaView(ctx, subject, shared.ID, panoramafixture.ViewQueryInput{})
		must(t, err)
		if len(ownerPage.Items) != 2 || ownerPage.Items[0].Record.ID != c || ownerPage.Items[1].Record.ID != a {
			t.Fatalf("partial editor changed hidden filter (rebind %v): %+v", rebind, ownerPage.Items)
		}
	}
	_, err = repo.Views.RefreshMetricChartSnapshot(ctx, actor, viewscontract.MetricChartSnapshotRefreshInput{Chart: snapRef, ChartRevision: snapChart.Revision})
	must(t, err)
	checkSum(snapChart.ID, "12")
	snapInput.Revision, snapInput.RebindFields = snapChart.Revision, true
	_, err = repo.Views.UpdatePanoramaMetricChart(ctx, actor, view.ID, snapChart.ID, snapInput)
	must(t, err)
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, caller, view.ID, snapChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")

	// Editors round-trip the visible operands when changing titles. This
	// cannot opt in to reinterpreting the old label as a different option.
	current, err := repo.Views.PanoramaView(ctx, actor, view.ID)
	must(t, err)
	jsonData, err := json.Marshal([]any{current, chart})
	must(t, err)
	for _, private := range []string{"columnBindings", "defaultBindings", "first-ready", "second-ready"} {
		if bytes.Contains(jsonData, []byte(private)) {
			t.Fatalf("internal binding %s exposed to client", private)
		}
	}
	newTitle := "工时清单"
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, view.ID, viewscontract.PanoramaViewEditInput{
		Revision: current.Revision, Name: &newTitle, DefaultOperations: input.DefaultOperations,
	})
	must(t, err)
	chartInput.Name, chartInput.Revision = "总工时", chart.Revision
	chart, err = repo.Views.UpdatePanoramaMetricChart(ctx, actor, view.ID, chart.ID, chartInput)
	must(t, err)
	checkRows(panoramafixture.ViewQueryInput{}, a, c)
	checkSum(chart.ID, "12")
	checkExport()
	checkBoards()
	checkRestricted()

	// A new sort and a new measure do not change an existing operand.
	current, err = repo.Views.PanoramaView(ctx, actor, view.ID)
	must(t, err)
	ordered := *input.DefaultOperations
	ordered.SortColumnID = "effort"
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, view.ID, viewscontract.PanoramaViewEditInput{
		Revision: current.Revision, DefaultOperations: &ordered,
	})
	must(t, err)
	checkRows(panoramafixture.ViewQueryInput{}, c, a)
	current, err = repo.Views.PanoramaView(ctx, actor, view.ID)
	must(t, err)
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, view.ID, viewscontract.PanoramaViewEditInput{
		Revision: current.Revision, DefaultOperations: input.DefaultOperations,
	})
	must(t, err)
	chartInput.Revision = chart.Revision
	chartInput.Query.Measures = append(chartInput.Query.Measures, viewscontract.PanoramaMetricMeasure{ID: "count", Operation: "count"})
	chart, err = repo.Views.UpdatePanoramaMetricChart(ctx, actor, view.ID, chart.ID, chartInput)
	must(t, err)
	checkSum(chart.ID, "12")

	// The second project is still on v1. Publish v2 retiring hours, then
	// publish v3 with the same key but a new ID and a different meaning.
	edit(second.ID, func(d *configmodel.ProjectDefinition) {
		d.Fields = slices.DeleteFunc(d.Fields, func(f configmodel.ProjectField) bool { return f.ID == "second-time" })
		d.Types[0].FieldBindings = slices.DeleteFunc(d.Types[0].FieldBindings, func(b configmodel.ProjectFieldBinding) bool { return b.FieldID == "second-time" })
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
		export, err := repo.Metrics.ExportMetricChartCSV(ctx, caller, ref)
		requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
		if len(export.CSV) > 0 {
			t.Errorf("invalid chart exported %q", export.CSV)
		}
	}
	assertRetired := func() {
		t.Helper()
		assertUnavailable()
		checkRestricted()
		// A broken source filter must not silently drop just that project
		// before the chart checks the bindings on its authorized sources.
		nativeDetail, err := repo.Views.PanoramaView(ctx, actor, nativeView.ID)
		must(t, err)
		if len(nativeDetail.Sources) != 2 || !nativeDetail.Sources[1].Unavailable || nativeDetail.Sources[1].Filter != nil || nativeDetail.DefaultOperations != nil {
			t.Fatalf("broken source missing repair signal: %+v", nativeDetail)
		}
		_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, caller, nativeView.ID, nativeChart.ID)
		requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
		_, err = repo.Panorama.QueryPanoramaView(ctx, subject, nativeView.ID, panoramafixture.ViewQueryInput{SkipViewDefaults: true})
		requireDomainError(t, err, http.StatusConflict, "panorama_view_source_unavailable")
		authorized, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, hidden), nativeView.ID, panoramafixture.ViewQueryInput{})
		must(t, err)
		if len(authorized.Items) != 1 || authorized.Items[0].Record.ID != a {
			t.Fatalf("inaccessible invalid source changed reader's results: %+v", authorized.Items)
		}
		detail, err := repo.Views.PanoramaView(ctx, actor, filtered.ID)
		must(t, err)
		if len(detail.Columns) != 2 || !detail.Columns[0].Unavailable || detail.Columns[0].OperationsKind != "" || detail.DefaultOperations != nil ||
			len(detail.Columns[0].Mappings) != 1 || detail.Columns[0].Mappings[0].FieldID != "first-time" {
			t.Fatalf("missing or retargeted field was not marked unavailable: %+v", detail)
		}
		_, err = repo.Panorama.QueryPanoramaView(ctx, subject, filtered.ID, panoramafixture.ViewQueryInput{})
		requireDomainError(t, err, http.StatusConflict, "panorama_view_defaults_unavailable")
		page, err := repo.Panorama.QueryPanoramaView(ctx, subject, filtered.ID, panoramafixture.ViewQueryInput{SkipViewDefaults: true})
		must(t, err)
		if len(page.Items) < 3 {
			t.Fatalf("expected authorized unfiltered data, got %+v", page.Items)
		}
	}
	assertRetired()
	edit(second.ID, func(d *configmodel.ProjectDefinition) {
		d.Fields = append(d.Fields, configmodel.ProjectField{ID: "cost", Key: "hours", Name: "费用", Kind: "number"})
		d.Types[0].FieldBindings = append(d.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "cost"})
	})
	expense := create(second, "D", "cost", "999", "ready")
	assertRetired()
	rows := checkRows(panoramafixture.ViewQueryInput{}, a, c, expense)
	for _, row := range rows.Items {
		if row.Record.ID == expense && row.DisplayValues["effort"] != "" {
			t.Fatalf("expense exposed as effort: %+v", row)
		}
	}
	// The editor explicitly drops the retired mapping but keeps both
	// projects as sources. Rebinding must not resurrect the removed mapping.
	damaged, err := repo.Views.PanoramaView(ctx, actor, filtered.ID)
	must(t, err)
	remaining := []viewscontract.PanoramaViewColumn{{ID: "effort", Mappings: slices.Clone(input.Columns[0].Mappings[:1])}, {ID: "phase"}}
	repaired, err := repo.Views.UpdatePanoramaView(ctx, actor, filtered.ID, viewscontract.PanoramaViewEditInput{
		Revision: damaged.Revision, Columns: &remaining, DefaultOperations: filteredInput.DefaultOperations, RebindFields: true,
	})
	must(t, err)
	if len(repaired.Sources) != 2 || repaired.Columns[0].Unavailable || repaired.DefaultOperations == nil {
		t.Fatalf("removed mapping blocked explicit rebind: %+v", repaired)
	}
	repairedPage, err := repo.Panorama.QueryPanoramaView(ctx, subject, filtered.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(repairedPage.Items) != 2 || repairedPage.Items[0].Record.ID != a || repairedPage.Items[1].Record.ID != b {
		t.Fatalf("repaired view selected an expense: %+v", repairedPage.Items)
	}
	// Only an explicit rebind reinterprets an unchanged operand. Replacing
	// the view mapping must never re-interpret an already saved report.
	current, err = repo.Views.PanoramaView(ctx, actor, view.ID)
	must(t, err)
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, view.ID, viewscontract.PanoramaViewEditInput{
		Revision: current.Revision, DefaultOperations: input.DefaultOperations, RebindFields: true,
	})
	must(t, err)
	checkRows(panoramafixture.ViewQueryInput{}, b, c, expense)
	current, err = repo.Views.PanoramaView(ctx, actor, view.ID)
	must(t, err)
	columns := current.Columns
	columns[0].Name = "费用"
	columns[0].Mappings = []viewscontract.PanoramaViewColumnMapping{{ProjectID: second.ID, TypeID: "work", FieldID: "cost"}}
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, view.ID, viewscontract.PanoramaViewEditInput{Revision: current.Revision, Columns: &columns})
	must(t, err)
	assertUnavailable()
	chartInput.Revision = chart.Revision
	chartInput.Query.Search = "D"
	_, err = repo.Views.UpdatePanoramaMetricChart(ctx, actor, view.ID, chart.ID, chartInput)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	chartInput.Query.Search = ""
	chartInput.Name = "费用汇总"
	chartInput.RebindFields = true
	chartInput.Revision = chart.Revision
	_, err = repo.Views.UpdatePanoramaMetricChart(ctx, actor, view.ID, chart.ID, chartInput)
	must(t, err)
	checkSum(chart.ID, "999")

	// A valid filter that happens to have no matching records is different
	// from an option that was removed and replaced by a namesake.
	spare := input
	spare.Name = "待分配"
	spare.Columns = input.Columns[1:]
	spare.DefaultOperations = &viewscontract.PanoramaViewOperations{Filter: &viewscontract.RecordQueryFilter{
		FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"待分配"`),
	}}
	emptyView, err := repo.Views.CreatePanoramaView(ctx, actor, spare)
	must(t, err)
	empty, err := repo.Panorama.QueryPanoramaView(ctx, subject, emptyView.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(empty.Items) != 0 || emptyView.Columns[0].Unavailable {
		t.Fatalf("valid empty filter treated as unavailable: %+v", emptyView)
	}
	edit(first.ID, func(d *configmodel.ProjectDefinition) {
		for _, field := range d.Fields {
			if field.ID == "first-state" {
				field.Options[2].ID = "first-replacement"
			}
		}
	})
	replacement := create(first, "E", "first-time", "18", "replacement")
	stale, err := repo.Views.PanoramaView(ctx, actor, emptyView.ID)
	must(t, err)
	if !stale.Columns[0].Unavailable || stale.DefaultOperations != nil {
		t.Errorf("invalid option must be marked unavailable: %+v", stale)
	}
	_, err = repo.Panorama.QueryPanoramaView(ctx, subject, emptyView.ID, panoramafixture.ViewQueryInput{})
	requireDomainError(t, err, http.StatusConflict, "panorama_view_defaults_unavailable")
	_, err = repo.Views.UpdatePanoramaView(ctx, actor, emptyView.ID, viewscontract.PanoramaViewEditInput{
		Revision: stale.Revision, DefaultOperations: spare.DefaultOperations, RebindFields: true,
	})
	must(t, err)
	rebound, err := repo.Panorama.QueryPanoramaView(ctx, subject, emptyView.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(rebound.Items) != 1 || rebound.Items[0].Record.ID != replacement {
		t.Fatalf("explicit rebind missed replacement option: %+v", rebound.Items)
	}
}

func TestFoundationDetailChartFieldSemanticsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	caller := viewFixtureMetricCaller(t, owner)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "详情图表字段语义")
	must(t, err)
	template := publishViewFixtureTemplate(t, repo, owner, space.ID, configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "父项", DetailMetricCharts: []configmodel.ProjectDetailMetricChart{{
				Key: "labor", Name: "已排期工时", Source: configmodel.ProjectDetailMetricSource{Kind: "hierarchy_children", TypeID: "child"},
				Query: viewscontract.PanoramaMetricQueryInput{
					Filter:   &viewscontract.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"就绪"`)},
					Measures: []viewscontract.PanoramaMetricMeasure{{ID: "sum", Operation: "sum", ColumnID: "time"}},
				}, Display: viewscontract.MetricChartDisplay{Type: "table"},
			}}},
			{ID: "child", Key: "child", Name: "子项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "phase"}, {FieldID: "time"}}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "phase", Key: "phase", Name: "阶段", Kind: "select", Options: []configmodel.Option{{ID: "first", Label: "就绪"}, {ID: "second", Label: "待定"}}},
			{ID: "time", Key: "hours", Name: "工时", Kind: "number"},
		},
		Relations: []configmodel.Relation{{ID: "children", Name: "直接子项", ReverseName: "直接父项", SourceTypeID: "parent", TargetTypeID: "child", Hierarchy: true}},
	})
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "详情图表", SpaceID: space.ID}, template)
	must(t, err)
	parent, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemcontract.CreateWorkItemInput{TypeID: "parent", Title: "上级"}, "")
	must(t, err)
	for option, value := range map[string]string{"first": "7", "second": "101"} {
		child, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemcontract.CreateWorkItemInput{TypeID: "child", Title: option, Values: map[string]json.RawMessage{
			"phase": json.RawMessage(`"` + option + `"`), "time": json.RawMessage(value),
		}}, "")
		must(t, err)
		_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, owner), project.ID, workitemcontract.Link{RelationID: "children", SourceID: parent.ID, TargetID: child.ID})
		must(t, err)
	}
	charts, err := repo.Metrics.RecordDetailMetricCharts(ctx, caller, project.ID, parent.ID)
	must(t, err)
	if len(charts) != 1 || !charts[0].Available {
		t.Fatalf("unexpected detail charts: %+v", charts)
	}
	check := func(expected string) {
		t.Helper()
		result, err := repo.Metrics.QueryRecordDetailMetricChart(ctx, caller, project.ID, parent.ID, charts[0].ID)
		must(t, err)
		if len(result.Buckets) != 1 || result.Buckets[0].Values["sum"] == nil {
			t.Fatalf("missing detail sum: %+v", result.Buckets)
		}
		if actual := *result.Buckets[0].Values["sum"]; actual != expected {
			t.Errorf("detail sum %s, want %s", actual, expected)
		}
	}
	check("7")
	_, err = editViewFixtureDefinition(t, ctx, repo, owner, project.ID, func(d *configmodel.ProjectDefinition) {
		for _, field := range d.Fields {
			if field.ID == "phase" {
				field.Options[0].Label, field.Options[1].Label = field.Options[1].Label, field.Options[0].Label
			}
		}
	})
	must(t, err)
	check("7")
	// Editing a different part of the query must keep the original filter.
	editChart := func(edit func(*viewscontract.PanoramaMetricQueryInput), expected string) {
		t.Helper()
		_, err := editViewFixtureDefinition(t, ctx, repo, owner, project.ID, func(d *configmodel.ProjectDefinition) {
			for i := range d.Types {
				if d.Types[i].ID == "parent" {
					edit(&d.Types[i].DetailMetricCharts[0].Query)
					return
				}
			}
			t.Fatal("missing parent type")
		})
		must(t, err)
		check(expected)
	}
	editChart(func(q *viewscontract.PanoramaMetricQueryInput) {
		q.Measures = append(q.Measures, viewscontract.PanoramaMetricMeasure{ID: "total", Operation: "count"})
	}, "7")
	// An intentionally replaced operand binds at the new publication.
	editChart(func(q *viewscontract.PanoramaMetricQueryInput) {
		q.Filter.Value = json.RawMessage(`"待定"`)
	}, "7")
	editChart(func(q *viewscontract.PanoramaMetricQueryInput) {
		q.Filter.Value = json.RawMessage(`"就绪"`)
	}, "101")
}
