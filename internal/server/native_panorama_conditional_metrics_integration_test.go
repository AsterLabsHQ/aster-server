package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exercisePanoramaConditionalMetrics(t *testing.T, repo *projectfixture.World, owner, reader testworld.Actor, view viewsmodel.PanoramaView,
	large, small, negative viewsmodel.PanoramaViewRecordRef,
) {
	t.Helper()
	ctx := t.Context()
	pending := &viewsmodel.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"待处理"`)}
	completed := &viewsmodel.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"完成"`)}
	largePending := &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
		*pending, {FieldID: "effort", Operator: "gt", Value: json.RawMessage("10")},
	}}
	input := viewsmodel.PanoramaMetricQueryInput{Search: "Release", Measures: []viewsmodel.PanoramaMetricMeasure{
		{ID: "all", Operation: "count"},
		{ID: "pending", Operation: "count", Filter: pending},
		{ID: "done", Operation: "count", Filter: completed},
		{ID: "done-sum", Operation: "sum", ColumnID: "effort", Filter: completed},
		{ID: "large-min", Operation: "min", ColumnID: "effort", Filter: largePending},
		{ID: "large-max", Operation: "max", ColumnID: "effort", Filter: largePending},
		{ID: "done-average", Operation: "avg", ColumnID: "effort", Filter: completed},
		{ID: "pending-sum", Operation: "sum", ColumnID: "effort", Filter: pending},
	}}
	read := func(input viewsmodel.PanoramaMetricQueryInput) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, input)
		must(t, err)
		return result
	}
	assertBucket := func(bucket metricsfixture.PanoramaMetricBucket, rows int64, values map[string]string) {
		t.Helper()
		if bucket.RowCount != rows || len(bucket.Values) != len(values) {
			t.Fatalf("conditional metrics changed the bucket scope: %+v", bucket)
		}
		for id, expected := range values {
			actual, exists := bucket.Values[id]
			if !exists || (actual == nil) != (expected == "") || (actual != nil && *actual != expected) {
				t.Fatalf("unexpected conditional metric %q in %+v, want %q", id, bucket, expected)
			}
		}
	}
	result := read(input)
	if len(result.Buckets) != 1 || result.Buckets[0].Keys == nil || len(result.Buckets[0].Keys) != 0 {
		t.Fatalf("conditional metric total returned unexpected groups: %+v", result)
	}
	expected := map[string]string{"all": "5", "pending": "2", "done": "2", "done-sum": "-2.5",
		"large-min": "9007199254740993", "large-max": "9007199254740993", "done-average": "-2.5", "pending-sum": "9007199254740993.25"}
	assertBucket(result.Buckets[0], 5, expected)
	unfilteredRevision := result.ViewRevision
	grouped := input
	grouped.Dimensions = []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "phase"}}
	result = read(grouped)
	if len(result.Buckets) != 3 || result.Buckets[2].Keys[0] != nil {
		t.Fatalf("conditional metrics hid an independent group: %+v", result)
	}
	assertBucket(result.Buckets[2], 1, map[string]string{"all": "1", "pending": "0", "done": "0", "done-sum": "",
		"large-min": "", "large-max": "", "done-average": "", "pending-sum": ""})
	intersection := input
	intersection.Filter = completed
	result = read(intersection)
	assertBucket(result.Buckets[0], 2, map[string]string{"all": "2", "pending": "0", "done": "2", "done-sum": "-2.5",
		"large-min": "", "large-max": "", "done-average": "-2.5", "pending-sum": ""})

	request := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(input), ViewRevision: unfilteredRevision, MeasureID: "pending", Keys: []*string{}, Limit: 1}
	first, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, request)
	must(t, err)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("conditional drilldown failed to paginate the selected measure: %+v", first)
	}
	request.Cursor = first.NextCursor
	changed := input
	changed.Measures = slices.Clone(input.Measures)
	changed.Measures[1].Filter = completed
	changedRequest := request
	changedRequest.Query = metricsQueryInput(changed)
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, changedRequest)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	changedRequest.ViewRevision = read(changed).ViewRevision
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, changedRequest)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	second, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, request)
	must(t, err)
	if len(second.Items) != 1 || second.NextCursor != "" || first.Items[0].Contribution != "1" || second.Items[0].Contribution != "1" {
		t.Fatalf("conditional drilldown included rows outside its predicate: %+v / %+v", first, second)
	}
	ids := []string{first.Items[0].Record.ID, second.Items[0].Record.ID}
	if !slices.Contains(ids, large.RecordID) || !slices.Contains(ids, small.RecordID) {
		t.Fatalf("conditional drilldown did not match both source labels: %+v", ids)
	}
	request.Cursor, request.MeasureID = "", "done-sum"
	amount, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, request)
	must(t, err)
	if len(amount.Items) != 1 || amount.Items[0].Record.ID != negative.RecordID || amount.Items[0].Contribution != "-2.5" || amount.NextCursor != "" {
		t.Fatalf("conditional sum drilldown included a missing value or ignored the predicate: %+v", amount)
	}
	invalid := viewsmodel.PanoramaMetricQueryInput{Search: "no rows match", Measures: []viewsmodel.PanoramaMetricMeasure{
		{ID: "probe", Operation: "count", Filter: &viewsmodel.RecordQueryFilter{FieldID: "restricted", Operator: "is_set"}},
	}}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), view.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")
	invalid.Measures[0].Filter = &viewsmodel.RecordQueryFilter{FieldID: "phase", Operator: "gt", Value: json.RawMessage(`"完成"`)}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")

	conditionalOnly := viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{
		{ID: "second-count", Operation: "count", Filter: &viewsmodel.RecordQueryFilter{FieldID: "second-effort", Operator: "is_set"}},
	}}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "第二来源有估分记录", Query: conditionalOnly})
	must(t, err)
	stored, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, chart.ID)
	must(t, err)
	if stored.Query == nil || stored.Query.Measures[0].Filter == nil || stored.Query.Measures[0].Filter.FieldID != "second-effort" {
		t.Fatalf("saved chart lost its measure-level condition: %+v", stored)
	}
	saved, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	assertBucket(saved.Buckets[0], 5, map[string]string{"second-count": "1"})
	savedDrill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: saved.ViewRevision, ChartRevision: saved.ChartRevision, MeasureID: "second-count", Keys: []*string{}}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, savedDrill)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Record.ID != small.RecordID || page.Items[0].Contribution != "1" {
		t.Fatalf("saved conditional count does not match its drilldown: %+v", page)
	}
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), small.ProjectID, reader.MemberID))
	defer func() {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), small.ProjectID, reader.MemberID, "viewer")
		if err != nil {
			t.Errorf("restore reader's project membership: %v", err)
		}
	}()
	unavailable, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, reader), view.ID, chart.ID)
	must(t, err)
	if unavailable.Available || unavailable.Query != nil {
		t.Fatalf("condition on an unavailable source left the saved chart usable: %+v", unavailable)
	}
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, savedDrill)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	must(t, repo.Views.DeletePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, chart.ID, chart.Revision))
}
