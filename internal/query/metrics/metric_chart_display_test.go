package metrics

import (
	"encoding/json"
	"errors"
	"ones.local/backend/internal/platform/errs"
	"reflect"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestMetricChartDisplayNormalizesAndValidatesMappings(t *testing.T) {
	oneDimension := PanoramaMetricDimension{Kind: "project"}
	count := PanoramaMetricMeasure{ID: "count", Operation: "count"}
	sum := PanoramaMetricMeasure{ID: "sum", Operation: "sum", ColumnID: "total"}
	grouped := PanoramaMetricQueryInput{
		Dimensions: []PanoramaMetricDimension{oneDimension, {Kind: "column", ColumnID: "label"}},
		Measures:   []PanoramaMetricMeasure{count, sum},
	}
	legacy := PanoramaMetricQueryInput{Dimension: &oneDimension, Measures: []PanoramaMetricMeasure{count}}
	total := PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{count}}
	index0, index1 := 0, 1
	for _, kind := range []string{"bar", "line", "horizontal_bar", "area", "table"} {
		t.Run(kind, func(t *testing.T) {
			got, err := configengine.NormalizeMetricChartDisplay(MetricChartDisplay{Type: kind}, grouped)
			if err != nil || !reflect.DeepEqual(got.Dimensions, []int{0, 1}) ||
				!reflect.DeepEqual(got.MeasureIDs, []string{"count", "sum"}) {
				t.Fatalf("display defaults changed query order: %+v, %v", got, err)
			}
		})
	}
	for _, kind := range []string{"donut", "funnel"} {
		t.Run(kind, func(t *testing.T) {
			got, err := configengine.NormalizeMetricChartDisplay(MetricChartDisplay{Type: kind}, legacy)
			if err != nil || !reflect.DeepEqual(got.Dimensions, []int{0}) || !reflect.DeepEqual(got.MeasureIDs, []string{"count"}) {
				t.Fatalf("single-dimension query did not supply mappings: %+v, %v", got, err)
			}
		})
	}
	if got, err := configengine.NormalizeMetricChartDisplay(MetricChartDisplay{Type: "indicator"}, total); err != nil ||
		len(got.Dimensions) != 0 || !reflect.DeepEqual(got.MeasureIDs, []string{"count"}) {
		t.Fatalf("unexpected indicator mapping: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		name    string
		query   PanoramaMetricQueryInput
		display MetricChartDisplay
	}{
		{"unknown type", grouped, MetricChartDisplay{Type: "radar"}},
		{"duplicate dimensions", grouped, MetricChartDisplay{Type: "table", Dimensions: []int{0, 0}}},
		{"negative dimension", grouped, MetricChartDisplay{Type: "table", Dimensions: []int{-1}}},
		{"unknown dimension", grouped, MetricChartDisplay{Type: "table", Dimensions: []int{2}}},
		{"duplicate measures", grouped, MetricChartDisplay{Type: "table", MeasureIDs: []string{"count", "count"}}},
		{"unknown measure", grouped, MetricChartDisplay{Type: "table", MeasureIDs: []string{"unknown"}}},
		{"no grouped bars", total, MetricChartDisplay{Type: "bar"}},
		{"bar cannot merge groups", grouped, MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"sum"}}},
		{"donut multiple dimensions", grouped, MetricChartDisplay{Type: "donut", MeasureIDs: []string{"count"}}},
		{"donut cannot merge groups", grouped, MetricChartDisplay{Type: "donut", Dimensions: []int{0}, MeasureIDs: []string{"sum"}}},
		{"funnel multiple measures", grouped, MetricChartDisplay{Type: "funnel", Dimensions: []int{0}}},
		{"indicator grouped query", grouped, MetricChartDisplay{Type: "indicator", MeasureIDs: []string{"count"}}},
		{"indicator sort", total, MetricChartDisplay{Type: "indicator", Sort: &MetricChartSort{MeasureID: "count", Direction: "asc"}}},
		{"ungrouped topN", total, MetricChartDisplay{Type: "table", TopN: 1}},
		{"excessive topN", grouped, MetricChartDisplay{Type: "table", TopN: maxPanoramaMetricBuckets + 1}},
		{"non-sort direction", grouped, MetricChartDisplay{Type: "table", Sort: &MetricChartSort{Dimension: &index0, Direction: "up"}}},
		{"ambiguous sort", grouped, MetricChartDisplay{Type: "table", Sort: &MetricChartSort{Dimension: &index0, MeasureID: "count", Direction: "asc"}}},
		{"unmapped dimension sort", grouped, MetricChartDisplay{Type: "table", Dimensions: []int{0},
			Sort: &MetricChartSort{Dimension: &index1, Direction: "asc"}}},
		{"unmapped measure sort", grouped, MetricChartDisplay{Type: "table", MeasureIDs: []string{"count"},
			Sort: &MetricChartSort{MeasureID: "sum", Direction: "desc"}}},
		{"pivot axes on table", grouped, MetricChartDisplay{Type: "table", Pivot: &MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}}}},
		{"missing axes", grouped, MetricChartDisplay{Type: "pivot"}},
		{"missing axis dimension", grouped, MetricChartDisplay{Type: "pivot", Pivot: &MetricChartPivot{RowDimensions: []int{0}}}},
		{"overlapping axes", grouped, MetricChartDisplay{Type: "pivot", Pivot: &MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{0}}}},
		{"hidden pivot dimension", grouped, MetricChartDisplay{Type: "pivot", Dimensions: []int{0},
			Pivot: &MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := configengine.NormalizeMetricChartDisplay(tc.display, tc.query)
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "invalid_metric_chart_display" {
				t.Fatalf("invalid display yielded %v", err)
			}
		})
	}
	input := MetricChartDisplay{Type: "pivot", Dimensions: []int{1, 0}, MeasureIDs: []string{"sum"},
		Pivot: &MetricChartPivot{RowDimensions: []int{1}, ColumnDimensions: []int{0}},
		Sort:  &MetricChartSort{Dimension: &index1, Direction: "desc"}, TopN: maxPanoramaMetricBuckets, ShowValues: true}
	got, err := configengine.NormalizeMetricChartDisplay(input, grouped)
	if err != nil || !reflect.DeepEqual(got, input) {
		t.Fatalf("authored mappings not retained: %+v, %v", got, err)
	}
	got.Dimensions[0], got.MeasureIDs[0], got.Pivot.RowDimensions[0], *got.Sort.Dimension = 0, "count", 0, 0
	if input.Dimensions[0] != 1 || input.MeasureIDs[0] != "sum" || input.Pivot.RowDimensions[0] != 1 || index1 != 1 {
		t.Fatal("normalized display shares mutable request configuration")
	}
}

func TestMetricChartPivotPreservesSparseTypedKeysAndFlatBuckets(t *testing.T) {
	str := func(value string) *string { return &value }
	display := MetricChartDisplay{Type: "pivot", Dimensions: []int{0, 1, 2}, MeasureIDs: []string{"selected"},
		Pivot: &MetricChartPivot{RowDimensions: []int{2, 0}, ColumnDimensions: []int{1}},
		TopN:  1, Sort: &MetricChartSort{MeasureID: "selected", Direction: "desc"}}
	original := []PanoramaMetricBucket{
		{Keys: []*string{str("x"), nil, str("a,b")}, RowCount: 2, Values: map[string]*string{"selected": str("2.5"), "unselected": str("1")}},
		{Keys: []*string{str("x"), str("null"), str("a,b")}, RowCount: 1, Values: map[string]*string{"selected": nil, "unselected": str("8")}},
		{Keys: []*string{str("x"), nil, str("a")}, RowCount: 3, Values: map[string]*string{"selected": str("-1"), "unselected": str("2")}},
	}
	result := PanoramaMetricResult{Buckets: original}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Buckets, original) || len(result.Buckets[0].Values) != 2 {
		t.Fatalf("display modified the drilldown buckets: %+v", result.Buckets)
	}
	raw, err := json.Marshal(result.Pivot)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"rows":[["a,b","x"],["a","x"]],"columns":[[null],["null"]],"cells":[{"row":0,"column":0,"rowCount":2,"values":{"selected":"2.5"}},{"row":0,"column":1,"rowCount":1,"values":{"selected":null}},{"row":1,"column":0,"rowCount":3,"values":{"selected":"-1"}}]}`
	if string(raw) != want {
		t.Fatalf("incorrect sparse pivot: %s", raw)
	}
	empty := PanoramaMetricResult{}
	if err := applyMetricChartDisplay(display, &empty); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(empty.Pivot)
	if err != nil || string(raw) != `{"rows":[],"columns":[],"cells":[]}` {
		t.Fatalf("empty pivot must return initialized axes and cells: %s, %v", raw, err)
	}
}
