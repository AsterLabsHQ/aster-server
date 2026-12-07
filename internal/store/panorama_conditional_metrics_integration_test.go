package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func exercisePanoramaConditionalMetrics(t *testing.T, repo *store.Store, owner, reader store.Principal, view store.PanoramaView,
	large, small, negative store.PanoramaViewRecordRef,
) {
	t.Helper()
	ctx := t.Context()
	pending := &store.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"待处理"`)}
	completed := &store.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"完成"`)}
	largePending := &store.RecordQueryFilter{All: []store.RecordQueryFilter{
		*pending, {FieldID: "effort", Operator: "gt", Value: json.RawMessage("10")},
	}}
	input := store.PanoramaMetricQueryInput{Search: "Release", Measures: []store.PanoramaMetricMeasure{
		{ID: "all", Operation: "count"},
		{ID: "pending", Operation: "count", Filter: pending},
		{ID: "done", Operation: "count", Filter: completed},
		{ID: "done-sum", Operation: "sum", ColumnID: "effort", Filter: completed},
		{ID: "large-min", Operation: "min", ColumnID: "effort", Filter: largePending},
		{ID: "large-max", Operation: "max", ColumnID: "effort", Filter: largePending},
		{ID: "done-average", Operation: "avg", ColumnID: "effort", Filter: completed},
		{ID: "pending-sum", Operation: "sum", ColumnID: "effort", Filter: pending},
	}}
	read := func(input store.PanoramaMetricQueryInput) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := queryPanoramaMetrics(repo, ctx, reader, view.ID, input)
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
	if len(result.Buckets) != 1 || result.Buckets[0].Key != nil {
		t.Fatalf("conditional metric total returned unexpected groups: %+v", result)
	}
	expected := map[string]string{"all": "5", "pending": "2", "done": "2", "done-sum": "-2.5",
		"large-min": "9007199254740993", "large-max": "9007199254740993", "done-average": "-2.5", "pending-sum": "9007199254740993.25"}
	assertBucket(result.Buckets[0], 5, expected)
	unfilteredRevision := result.ViewRevision
	grouped := input
	grouped.Dimensions = []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "phase"}}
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
	first, err := drilldownPanoramaMetrics(repo, ctx, reader, view.ID, request)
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
	_, err = drilldownPanoramaMetrics(repo, ctx, reader, view.ID, changedRequest)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	changedRequest.ViewRevision = read(changed).ViewRevision
	_, err = drilldownPanoramaMetrics(repo, ctx, reader, view.ID, changedRequest)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	second, err := drilldownPanoramaMetrics(repo, ctx, reader, view.ID, request)
	must(t, err)
	if len(second.Items) != 1 || second.NextCursor != "" || first.Items[0].Contribution != "1" || second.Items[0].Contribution != "1" {
		t.Fatalf("conditional drilldown included rows outside its predicate: %+v / %+v", first, second)
	}
	ids := []string{first.Items[0].Record.ID, second.Items[0].Record.ID}
	if !slices.Contains(ids, large.RecordID) || !slices.Contains(ids, small.RecordID) {
		t.Fatalf("conditional drilldown did not match both source labels: %+v", ids)
	}
	request.Cursor, request.MeasureID = "", "done-sum"
	amount, err := drilldownPanoramaMetrics(repo, ctx, reader, view.ID, request)
	must(t, err)
	if len(amount.Items) != 1 || amount.Items[0].Record.ID != negative.RecordID || amount.Items[0].Contribution != "-2.5" || amount.NextCursor != "" {
		t.Fatalf("conditional sum drilldown included a missing value or ignored the predicate: %+v", amount)
	}
	invalid := store.PanoramaMetricQueryInput{Search: "no rows match", Measures: []store.PanoramaMetricMeasure{
		{ID: "probe", Operation: "count", Filter: &store.RecordQueryFilter{FieldID: "restricted", Operator: "is_set"}},
	}}
	_, err = queryPanoramaMetrics(repo, ctx, owner, view.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")
	invalid.Measures[0].Filter = &store.RecordQueryFilter{FieldID: "phase", Operator: "gt", Value: json.RawMessage(`"完成"`)}
	_, err = queryPanoramaMetrics(repo, ctx, reader, view.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")

	conditionalOnly := store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{
		{ID: "second-count", Operation: "count", Filter: &store.RecordQueryFilter{FieldID: "second-effort", Operator: "is_set"}},
	}}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(owner), view.ID, store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "第二来源有估分记录", Query: conditionalOnly})
	must(t, err)
	stored, err := viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(owner), view.ID, chart.ID)
	must(t, err)
	if stored.Query == nil || stored.Query.Measures[0].Filter == nil || stored.Query.Measures[0].Filter.FieldID != "second-effort" {
		t.Fatalf("saved chart lost its measure-level condition: %+v", stored)
	}
	saved, err := queryPanoramaMetricChart(repo, ctx, reader, view.ID, chart.ID)
	must(t, err)
	assertBucket(saved.Buckets[0], 5, map[string]string{"second-count": "1"})
	savedDrill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: saved.ViewRevision, ChartRevision: saved.ChartRevision, MeasureID: "second-count", Keys: []*string{}}
	page, err := drilldownPanoramaMetricChart(repo, ctx, reader, view.ID, chart.ID, savedDrill)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Record.ID != small.RecordID || page.Items[0].Contribution != "1" {
		t.Fatalf("saved conditional count does not match its drilldown: %+v", page)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), small.ProjectID, reader.MemberID))
	defer func() {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), small.ProjectID, reader.MemberID, "viewer")
		if err != nil {
			t.Errorf("restore reader's project membership: %v", err)
		}
	}()
	unavailable, err := viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(reader), view.ID, chart.ID)
	must(t, err)
	if unavailable.Available || unavailable.Query != nil {
		t.Fatalf("condition on an unavailable source left the saved chart usable: %+v", unavailable)
	}
	_, err = queryPanoramaMetricChart(repo, ctx, reader, view.ID, chart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	_, err = drilldownPanoramaMetricChart(repo, ctx, reader, view.ID, chart.ID, savedDrill)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	must(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(owner), view.ID, chart.ID, chart.Revision))
}
