package metrics

import (
	"errors"
	"maps"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
)

func TestPanoramaMetricPersonalPlanQuery(t *testing.T) {
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	query := metricsquery.PanoramaMetricQueryInput{
		Object:    panoramaMetricObjectNodePersonalPlan,
		DateRange: window,
		Dimension: &metricsquery.PanoramaMetricDimension{Kind: "column", ColumnID: panoramaMetricMemberID},
		Measures: []PanoramaMetricMeasure{
			{ID: "nodes", Operation: "count", Filter: &RecordQueryFilter{FieldID: "status", Operator: "eq", Value: []byte(`"active"`)}},
			{ID: "allocated", Operation: "sum", ColumnID: "allocatedMinutes"},
		},
	}
	kinds := objectMetricKinds(query.Object)
	if !maps.Equal(kinds, map[string]string{
		"name": "text", "status": "text", panoramaMetricMemberID: "text", "estimatedMinutes": "number", "allocatedMinutes": "number",
	}) {
		t.Fatalf("unexpected personal plan metric columns: %v", kinds)
	}
	normalized, err := configengine.NormalizePanoramaMetricQuery(query)
	if err != nil || normalized.DateRange == nil || normalized.DateRange == window || *normalized.DateRange != *window {
		t.Fatalf("personal plan query did not preserve a copied planned range: %#v, %v", normalized, err)
	}
	if _, _, err := resolvePanoramaMetricColumns(normalized, kinds); err != nil {
		t.Fatal(err)
	}

	query.ActualDateRange = window
	query.Measures[1].ColumnID = panoramaMetricActualMinutes
	_, err = configengine.NormalizePanoramaMetricQuery(query)
	var problem *errs.Error
	if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_metric_actual_date_range" {
		t.Fatalf("personal plan query with an actual date range returned %v", err)
	}
	query.ActualDateRange = nil
	for _, columnID := range []string{panoramaMetricActualMinutes, panoramaMetricEntryCount} {
		query.Measures[1].ColumnID = columnID
		_, _, err := resolvePanoramaMetricColumns(query, kinds)
		if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_view_column" {
			t.Fatalf("personal plan metric on %s returned %v", columnID, err)
		}
	}
}

func TestPanoramaMetricPersonalWorkloadQuery(t *testing.T) {
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-05"}
	query := metricsquery.PanoramaMetricQueryInput{
		Object: panoramaMetricObjectNodePersonalWorkload, DateRange: window,
		Measures: []PanoramaMetricMeasure{{ID: "workload", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	kinds := objectMetricKinds(query.Object)
	planKinds := objectMetricKinds(panoramaMetricObjectNodePersonalPlan)
	if !maps.Equal(kinds, planKinds) {
		t.Fatalf("unexpected personal workload metric columns: %v", kinds)
	}
	if _, _, err := resolvePanoramaMetricColumns(query, kinds); err != nil {
		t.Fatal(err)
	}
	query.ActualDateRange = window
	if _, err := configengine.NormalizePanoramaMetricQuery(query); err == nil {
		t.Fatal("personal workload cannot use the actual work-time ledger")
	}
}
