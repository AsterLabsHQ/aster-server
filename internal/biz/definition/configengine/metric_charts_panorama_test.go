package configengine

import "testing"

func TestMetricWorkItemProperties(t *testing.T) {
	for _, tc := range []struct {
		property, period, object string
		valid                    bool
	}{
		{"status", "", "", true}, {"statusCategory", "", "work_item", true},
		{"type", "", "", true}, {"assignee", "", "", true}, {"due_date", "quarter", "", true},
		{"status", "day", "", false}, {"statusCategory", "week", "", false},
		{"type", "month", "", false}, {"assignee", "quarter", "", false},
		{"assignee", "", "node", false}, {"priority", "", "", false}, {"status_category", "", "", false},
	} {
		dim := PanoramaMetricDimension{Kind: "property", Property: tc.property, Granularity: tc.period}
		query, err := NormalizePanoramaMetricQuery(PanoramaMetricQueryInput{
			Object: tc.object, Dimensions: []PanoramaMetricDimension{dim},
			Measures: []PanoramaMetricMeasure{{ID: "items", Operation: "count"}},
		})
		if (err == nil) != tc.valid || (err == nil && (query.Object != "work_item" || query.Dimensions[0] != dim)) {
			t.Errorf("dimension %+v object %q: query=%+v err=%v", dim, tc.object, query, err)
		}
	}
}

func TestMetricColumnDimensions(t *testing.T) {
	for _, kind := range []string{"member", "multi_member", "multi_select", "tags"} {
		t.Run(kind, func(t *testing.T) {
			dim := PanoramaMetricDimension{Kind: "column", ColumnID: "group"}
			query := PanoramaMetricQueryInput{Dimensions: []PanoramaMetricDimension{dim},
				Measures: []PanoramaMetricMeasure{{ID: "items", Operation: "count"}}}
			kinds := map[string]string{"group": kind}
			if err := validatePanoramaMetricColumns(query, kinds); err != nil {
				t.Fatal(err)
			}
			if err := validatePanoramaMetricColumns(query, nil); err == nil {
				t.Fatal("unreadable column accepted")
			}
			query.Dimensions[0].Granularity = "day"
			if err := validatePanoramaMetricColumns(query, kinds); err == nil {
				t.Fatal("date period accepted")
			}
			query.Dimensions[0] = dim
			query.Filter = &RecordQueryFilter{FieldID: "group", Operator: "is_set"}
			if err := validatePanoramaMetricColumns(query, kinds); err == nil {
				t.Fatal("scalar filter accepted")
			}
			query.Filter = nil
			query.Measures[0] = PanoramaMetricMeasure{ID: "total", Operation: "sum", ColumnID: "group"}
			if err := validatePanoramaMetricColumns(query, kinds); err == nil {
				t.Fatal("numeric measure accepted")
			}
		})
	}
}
