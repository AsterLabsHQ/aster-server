package api_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/metricsfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func exercisePanoramaDerivedMetrics(t *testing.T, repo *projectfixture.World, owner, reader testworld.Actor, view viewscontract.PanoramaView,
	effortRecords, completedRecords [2]viewscontract.PanoramaViewRecordRef, participant viewscontract.PanoramaViewRecordRef,
) {
	t.Helper()
	ctx := t.Context()
	firstProject, secondProject := effortRecords[0].ProjectID, effortRecords[1].ProjectID
	ref := func(id string) viewscontract.PanoramaMetricFormulaOperand {
		return viewscontract.PanoramaMetricFormulaOperand{MeasureID: id}
	}
	number := func(value string) viewscontract.PanoramaMetricFormulaOperand {
		return viewscontract.PanoramaMetricFormulaOperand{Value: &value}
	}
	formula := func(id, op string, left, right viewscontract.PanoramaMetricFormulaOperand) viewscontract.PanoramaMetricMeasure {
		return viewscontract.PanoramaMetricMeasure{ID: id, Operation: "formula", Formula: &viewscontract.PanoramaMetricFormula{Operator: op, Left: left, Right: right}}
	}
	completed := &viewscontract.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"完成"`)}
	pending := &viewscontract.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"待处理"`)}
	input := viewscontract.PanoramaMetricQueryInput{Search: "Release", Measures: []viewscontract.PanoramaMetricMeasure{
		formula("percent", "multiply", ref("rate"), number("100")),
		formula("rate", "divide", ref("complete"), ref("all")),
		{ID: "all", Operation: "count"}, {ID: "complete", Operation: "count", Filter: completed},
		{ID: "effort", Operation: "sum", ColumnID: "effort", Filter: pending},
		formula("remaining", "subtract", ref("all"), ref("complete")),
		formula("effort-per-finished", "divide", ref("effort"), ref("complete")),
		formula("precise-total", "add", ref("effort"), number("0.000000000000000001")),
	}}
	read := func(query viewscontract.PanoramaMetricQueryInput) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, query)
		must(t, err)
		return result
	}
	assertValues := func(bucket metricsfixture.PanoramaMetricBucket, expected map[string]string) {
		t.Helper()
		for id, want := range expected {
			value, exists := bucket.Values[id]
			if !exists || (value == nil) != (want == "") || (value != nil && *value != want) {
				t.Fatalf("unexpected derived value for %q in %+v, want %q", id, bucket, want)
			}
		}
	}
	total := read(input)
	if len(total.Buckets) != 1 || total.Buckets[0].RowCount != 5 || len(total.Buckets[0].Values) != len(input.Measures) {
		t.Fatalf("derived metrics changed the input dataset: %+v", total)
	}
	assertValues(total.Buckets[0], map[string]string{
		"percent": "40", "rate": "0.4", "all": "5", "complete": "2", "effort": "9007199254740993.25", "remaining": "3",
		"effort-per-finished": "4503599627370496.625", "precise-total": "9007199254740993.250000000000000001",
	})
	grouped := input
	grouped.Dimensions = []viewscontract.PanoramaMetricDimension{{Kind: "project"}}
	groups := read(grouped)
	index := slices.IndexFunc(groups.Buckets, func(bucket metricsfixture.PanoramaMetricBucket) bool {
		return len(bucket.Keys) == 1 && bucket.Keys[0] != nil && *bucket.Keys[0] == firstProject
	})
	if len(groups.Buckets) != 2 || index < 0 {
		t.Fatalf("derived values were not grouped by the source projects: %+v", groups)
	}
	assertValues(groups.Buckets[index], map[string]string{"rate": "0.333333333333", "percent": "33.333333333333"})
	blank := input
	blank.Search = "no rows match"
	zero := read(blank)
	if len(zero.Buckets) != 1 || zero.Buckets[0].RowCount != 0 {
		t.Fatalf("empty inputs lost the ungrouped derived bucket: %+v", zero)
	}
	assertValues(zero.Buckets[0], map[string]string{"rate": "", "percent": "", "remaining": "0", "effort-per-finished": "", "precise-total": ""})
	blank.Measures = []viewscontract.PanoramaMetricMeasure{
		formula("literal", "divide", number("7"), number("8")), formula("zero-denominator", "divide", number("7"), number("0")),
	}
	constant := read(blank)
	assertValues(constant.Buckets[0], map[string]string{"literal": "0.875", "zero-denominator": ""})
	constPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(blank), Keys: []*string{}, MeasureID: "literal", ViewRevision: constant.ViewRevision,
	})
	must(t, err)
	if len(constPage.Items) != 0 || constPage.NextCursor != "" {
		t.Fatalf("constant-only formula fabricated work-item contributions: %+v", constPage)
	}
	for _, invalid := range [][]viewscontract.PanoramaMetricMeasure{
		{formula("missing-ref", "add", ref("absent"), number("1"))},
		{formula("recursive", "add", ref("recursive"), number("1"))},
		{formula("a", "add", ref("b"), number("1")), formula("b", "divide", ref("a"), number("2"))},
		{formula("bad-decimal", "add", number("NaN"), number("1"))},
		{formula("oversized-constant", "add", number("1e10000"), number("1"))},
	} {
		_, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, viewscontract.PanoramaMetricQueryInput{Measures: invalid})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_metric_formula")
	}

	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, viewscontract.MetricChartInput{Display: viewscontract.MetricChartDisplay{Type: "table"}, Name: "跨项目完成率", Query: input})
	must(t, err)
	saved, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	assertValues(saved.Buckets[0], map[string]string{"percent": "40"})
	request := metricsfixture.PanoramaMetricDrilldownInput{
		Keys: []*string{}, MeasureID: "percent", ViewRevision: saved.ViewRevision, ChartRevision: saved.ChartRevision, Limit: 1,
	}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("derived drilldown did not page a multi-source bucket: %+v", page)
	}
	collected := slices.Clone(page.Items)
	for range 4 {
		request.Cursor = page.NextCursor
		page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
		must(t, err)
		if len(page.Items) != 1 {
			t.Fatalf("expected a single remaining derived contribution row: %+v", page)
		}
		collected = append(collected, page.Items[0])
	}
	if page.NextCursor != "" || len(collected) != 5 {
		t.Fatalf("derived drilldown returned duplicate or extra records: %+v", page)
	}
	expected := map[string]map[string]string{participant.RecordID: {"all": "1"}}
	for _, ref := range effortRecords {
		expected[ref.RecordID] = map[string]string{"all": "1"}
	}
	for _, ref := range completedRecords {
		expected[ref.RecordID] = map[string]string{"all": "1", "complete": "1"}
	}
	for _, item := range collected {
		if item.Contribution != "" || !maps.Equal(item.Contributions, expected[item.Record.ID]) || item.Record.Values["restricted"] != nil {
			t.Fatalf("derived drilldown returned an invalid contribution set: %+v", item)
		}
		delete(expected, item.Record.ID)
	}
	if len(expected) != 0 {
		t.Fatalf("derived drilldown missed live contributors: %+v", expected)
	}
	request.Cursor, request.Limit, request.MeasureID = "", 100, "effort-per-finished"
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	if len(page.Items) != 4 {
		t.Fatalf("derived drilldown did not use the union of both conditional operands: %+v", page)
	}
	byID := make(map[string]map[string]string)
	for _, item := range page.Items {
		byID[item.Record.ID] = item.Contributions
	}
	if !maps.Equal(byID[effortRecords[0].RecordID], map[string]string{"effort": "9007199254740993"}) ||
		!maps.Equal(byID[effortRecords[1].RecordID], map[string]string{"effort": "0.25"}) ||
		!maps.Equal(byID[completedRecords[0].RecordID], map[string]string{"complete": "1"}) ||
		!maps.Equal(byID[completedRecords[1].RecordID], map[string]string{"complete": "1"}) {
		t.Fatalf("conditional operands disagreed with the aggregate: %+v", byID)
	}
	request.MeasureID = "complete"
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	if len(page.Items) != 2 || page.Items[0].Contribution != "1" || page.Items[0].Contributions != nil {
		t.Fatalf("base drilldown no longer returns the legacy scalar contribution: %+v", page)
	}
	anchorQuery := input
	anchorQuery.Filter = pending
	anchorRequest := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(anchorQuery), Keys: []*string{}, MeasureID: "precise-total", ViewRevision: readPanoramaQueryRevision(t, repo, reader, view.ID, anchorQuery), Limit: 1}
	anchorPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, anchorRequest)
	must(t, err)
	if len(anchorPage.Items) != 1 || anchorPage.NextCursor == "" {
		t.Fatalf("expected a paged derived metric with two source amounts: %+v", anchorPage)
	}
	anchorItem := anchorPage.Items[0]
	anchor, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), anchorItem.Project.ID, anchorItem.Record.ID)
	must(t, err)
	updated, err := updateAPITestRecord(t, repo.WorkItems, ctx, owner, anchorItem.Project.ID, anchor.ID, workitemcontract.UpdateRecordTxInput{
		Revision: anchor.Revision, Values: map[string]json.RawMessage{"amount": json.RawMessage("8.25")},
	})
	must(t, err)
	anchorRequest.Cursor = anchorPage.NextCursor
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, anchorRequest)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, anchorItem.Project.ID, anchor.ID, workitemcontract.UpdateRecordTxInput{
		Revision: updated.Revision, Values: map[string]json.RawMessage{"amount": anchor.Values["amount"]},
	})
	must(t, err)

	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), secondProject, reader.MemberID))
	defer func() {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), secondProject, reader.MemberID, "viewer")
		if err != nil {
			t.Errorf("restore reader's project membership: %v", err)
		}
	}()
	saved, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	assertValues(saved.Buckets[0], map[string]string{"percent": "33.333333333333", "effort": "9007199254740993"})
	request.ViewRevision, request.MeasureID = saved.ViewRevision, "percent"
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	if len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(item metricsfixture.PanoramaMetricDrilldownItem) bool { return item.Project.ID == secondProject }) {
		t.Fatalf("revoked source still contributed to a formula: %+v", page)
	}
	noSourceReader := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang"}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), view.SpaceID, noSourceReader.MemberID, "member")
	must(t, err)
	spaceView, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewscontract.PanoramaViewInput{
		Name: "无来源权限的浏览场景", SpaceID: view.SpaceID, Visibility: "shared", Sources: view.Sources,
	})
	must(t, err)
	withoutSources, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, noSourceReader), spaceView.ID, blank)
	must(t, err)
	if len(withoutSources.Buckets) != 1 || withoutSources.Buckets[0].RowCount != 0 {
		t.Fatalf("constant-only formulas require an empty grand total even without readable sources: %+v", withoutSources)
	}
	assertValues(withoutSources.Buckets[0], map[string]string{"literal": "0.875", "zero-denominator": ""})
	must(t, repo.Views.DeletePanoramaView(ctx, viewFixtureActor(t, owner), spaceView.ID, spaceView.Revision))
	must(t, repo.Views.DeletePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, chart.ID, chart.Revision))
}
