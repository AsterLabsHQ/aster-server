package store

import (
	"encoding/csv"
	"reflect"
	"strings"
	"testing"
)

func TestMetricChartCSVUsesAuthorizedBucketShapeAndExactDecimals(t *testing.T) {
	textGroup := "=HYPERLINK(\"https://example.test\")"
	singleGroup := "-record-label"
	first, second := "-9999999999999999.000000123", "0.00000000000000000001"
	query := PanoramaMetricQueryInput{
		Dimensions: []PanoramaMetricDimension{{Kind: "column", ColumnID: "label"}, {Kind: "project"}},
		Measures:   []PanoramaMetricMeasure{{ID: "second"}, {ID: "first"}},
	}
	tests := []struct {
		name    string
		query   PanoramaMetricQueryInput
		buckets []PanoramaMetricBucket
		want    [][]string
	}{
		{"multi", query, []PanoramaMetricBucket{{Keys: []*string{&textGroup, nil}, RowCount: 7,
			Values: map[string]*string{"first": &first, "second": &second}}},
			[][]string{
				{"group:label", "group:project", "row_count", "metric:second", "metric:first"},
				{"'" + textGroup, "", "7", second, first},
			}},
		{"single", PanoramaMetricQueryInput{Dimension: &PanoramaMetricDimension{Kind: "column", ColumnID: "label"},
			Measures: query.Measures}, []PanoramaMetricBucket{{Key: &singleGroup, RowCount: 1, Values: map[string]*string{}}},
			[][]string{{"group:label", "row_count", "metric:second", "metric:first"}, {"'" + singleGroup, "1", "", ""}}},
		{"empty", query, nil, [][]string{{"group:label", "group:project", "row_count", "metric:second", "metric:first"}}},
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
