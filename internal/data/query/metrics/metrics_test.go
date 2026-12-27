package metrics

import (
	"encoding/csv"
	"reflect"
	"strings"
	"testing"

	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
)

func TestMetricChartCSVUsesAuthorizedBucketShapeAndExactDecimals(t *testing.T) {
	textGroup := `=HYPERLINK("https://example.test")`
	singleGroup := "-record-label"
	weekBucket, monthBucket := "2025-12-29", "2026-01-01"
	first, second := "-9999999999999999.000000123", "0.00000000000000000001"
	query := metricsquery.PanoramaMetricQueryInput{
		Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: "label"}, {Kind: "project"}},
		Measures:   []PanoramaMetricMeasure{{ID: "second"}, {ID: "first"}},
	}
	tests := []struct {
		name    string
		query   metricsquery.PanoramaMetricQueryInput
		buckets []metricsquery.PanoramaMetricBucket
		want    [][]string
	}{
		{
			name:  "multi",
			query: query,
			buckets: []metricsquery.PanoramaMetricBucket{{
				Keys: []*string{&textGroup, nil}, RowCount: 7,
				Values: map[string]*string{"first": &first, "second": &second},
			}},
			want: [][]string{
				{"group:label", "group:project", "row_count", "metric:second", "metric:first"},
				{"'" + textGroup, "", "7", second, first},
			},
		},
		{
			name: "single",
			query: metricsquery.PanoramaMetricQueryInput{
				Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: "label"}},
				Measures:   query.Measures,
			},
			buckets: []metricsquery.PanoramaMetricBucket{{Keys: []*string{&singleGroup}, RowCount: 1, Values: map[string]*string{}}},
			want:    [][]string{{"group:label", "row_count", "metric:second", "metric:first"}, {"'" + singleGroup, "1", "", ""}},
		},
		{
			name:    "empty",
			query:   query,
			buckets: nil,
			want:    [][]string{{"group:label", "group:project", "row_count", "metric:second", "metric:first"}},
		},
		{
			name: "date_buckets",
			query: metricsquery.PanoramaMetricQueryInput{
				Dimensions: []metricsquery.PanoramaMetricDimension{
					{Kind: "property", Property: "created_at", Granularity: "week"},
					{Kind: "column", ColumnID: "release_date", Granularity: "month"},
				},
				Measures: query.Measures,
			},
			buckets: []metricsquery.PanoramaMetricBucket{{
				Keys: []*string{&weekBucket, &monthBucket}, RowCount: 3, Values: map[string]*string{},
			}},
			want: [][]string{
				{"group:created_at:week", "group:release_date:month", "row_count", "metric:second", "metric:first"},
				{"2025-12-29", "2026-01-01", "3", "", ""},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := encodeMetricChartCSV(savedMetricChartData{query: test.query, buckets: test.buckets})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := csv.NewReader(strings.NewReader(string(result.CSV))).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			if result.Count != len(test.buckets) || !reflect.DeepEqual(rows, test.want) {
				t.Fatalf("CSV rows = %#v, count = %d; want %#v", rows, result.Count, test.want)
			}
		})
	}
}

func TestPanoramaMetricPersonalPlanCursorAnchor(t *testing.T) {
	estimate := 60
	object := querypanorama.MetricObjectRow{
		NodeID: "review", MemberID: "owner", EstimateMinutes: &estimate,
		PlannedStartDate: "2026-01-05", PlannedDueDate: "2026-01-06", PersonalPlanScope: "workflow-pin-1",
	}
	match := panoramaMetricObjectMatch{}
	plan := metricsquery.PanoramaMetricQueryInput{Object: panoramaMetricObjectNodePersonalPlan}
	current := match.anchor(object, plan)

	changedDates := object
	changedDates.PlannedDueDate = "2026-01-07"
	if match.anchor(changedDates, plan) == current {
		t.Fatal("own date change must stale a personal plan cursor even without windowed allocation")
	}
	changedWorkflow := object
	changedWorkflow.PersonalPlanScope = "workflow-pin-2"
	if match.anchor(changedWorkflow, plan) == current {
		t.Fatal("a workflow migration must stale the personal plan cursor even when own plan values are the same")
	}
	object.PersonalPlanScope, changedDates.PersonalPlanScope = "", ""
	ordinary := metricsquery.PanoramaMetricQueryInput{Object: panoramaMetricObjectNode}
	if match.anchor(object, ordinary) != match.anchor(changedDates, ordinary) {
		t.Fatal("ordinary object cursors without a date range must retain their prior anchor semantics")
	}
}

func TestPanoramaMetricPersonalWorkloadCursorAnchor(t *testing.T) {
	estimate := 60
	first := querypanorama.MetricSchedule{StartDate: "2026-01-05", DueDate: "2026-01-05", EstimateMinutes: &estimate}
	second := querypanorama.MetricSchedule{StartDate: "2026-01-06", DueDate: "2026-01-06", EstimateMinutes: &estimate}
	row := querypanorama.MetricObjectRow{
		NodeID: "review", MemberID: "owner", PersonalPlanScope: "workflow-pin",
		PersonalWorkloadSchedules: []querypanorama.MetricSchedule{first, second},
	}
	match := panoramaMetricObjectMatch{}
	query := metricsquery.PanoramaMetricQueryInput{
		Object:    panoramaMetricObjectNodePersonalWorkload,
		DateRange: &PanoramaMetricDateRange{StartDate: first.StartDate, EndDate: first.DueDate},
	}
	anchor := match.anchor(row, query)
	changed := row
	changed.PersonalWorkloadSchedules = []querypanorama.MetricSchedule{second, {StartDate: "2026-01-05"}, first}
	if match.anchor(changed, query) != anchor {
		t.Fatal("component order and unknown minutes must not change the contribution anchor")
	}
	changed.PersonalWorkloadSchedules[2].DueDate = "2026-01-06"
	if match.anchor(changed, query) == anchor {
		t.Fatal("a changed component schedule must change the windowed contribution anchor")
	}
	query.DateRange = nil
	if match.anchor(changed, query) != match.anchor(row, query) {
		t.Fatal("component dates must not change an unwindowed anchor with unchanged projected values")
	}
}

func TestValidateMetricChartRef(t *testing.T) {
	const chartID = "019951e3-2c18-7000-8000-000000000011"
	const boardID = "019951e3-2c18-7000-8000-000000000021"
	const recordID = "019951e3-2c18-7000-8000-000000000041"
	valid := []metricsquery.MetricChartRef{
		{Kind: metricChartPanoramaViewOwner, ChartID: chartID, ViewID: "portfolio"},
		{Kind: metricChartProjectViewOwner, ChartID: chartID, ProjectID: "delivery", ViewID: "release"},
		{Kind: metricChartBoardOwner, ChartID: chartID, BoardID: boardID},
		{Kind: metricChartDetailOwner, ChartID: chartID, ProjectID: "delivery", RecordID: recordID},
	}
	for _, ref := range valid {
		if err := validateMetricChartRef(ref); err != nil {
			t.Fatalf("expected valid ref %+v, got %v", ref, err)
		}
	}
	invalid := []metricsquery.MetricChartRef{
		{Kind: metricChartPanoramaViewOwner, ChartID: "bad", ViewID: "portfolio"},
		{Kind: metricChartProjectViewOwner, ChartID: chartID, ViewID: "release"},
		{Kind: metricChartBoardOwner, ChartID: chartID, BoardID: "not-uuid"},
		{Kind: metricChartDetailOwner, ChartID: chartID, ProjectID: "delivery", RecordID: "bad"},
		{Kind: "unknown", ChartID: chartID},
	}
	for _, ref := range invalid {
		if err := validateMetricChartRef(ref); err == nil {
			t.Fatalf("expected invalid ref %+v to fail", ref)
		}
	}
}
