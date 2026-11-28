package store

import (
	"errors"
	"maps"
	"math"
	"net/http"
	"strconv"
	"testing"
)

func TestPanoramaMetricPersonalPlanQuery(t *testing.T) {
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	query := PanoramaMetricQueryInput{
		Object:    panoramaMetricObjectNodePersonalPlan,
		DateRange: window,
		Dimension: &PanoramaMetricDimension{Kind: "column", ColumnID: panoramaMetricMemberID},
		Measures: []PanoramaMetricMeasure{
			{ID: "nodes", Operation: "count", Filter: &RecordQueryFilter{FieldID: "status", Operator: "eq", Value: []byte(`"active"`)}},
			{ID: "allocated", Operation: "sum", ColumnID: "allocatedMinutes"},
		},
	}
	kinds := panoramaMetricKinds(PanoramaView{}, nil, query)
	if !maps.Equal(kinds, map[string]string{
		"name": "text", "status": "text", panoramaMetricMemberID: "text", "estimatedMinutes": "number", "allocatedMinutes": "number",
	}) {
		t.Fatalf("unexpected personal plan metric columns: %v", kinds)
	}
	normalized, err := normalizePanoramaMetricQuery(query)
	if err != nil || normalized.DateRange == nil || normalized.DateRange == window || *normalized.DateRange != *window {
		t.Fatalf("personal plan query did not preserve a copied planned range: %#v, %v", normalized, err)
	}
	if _, _, err := resolvePanoramaMetricColumns(normalized, kinds); err != nil {
		t.Fatal(err)
	}

	query.ActualDateRange = window
	query.Measures[1].ColumnID = panoramaMetricActualMinutes
	_, err = normalizePanoramaMetricQuery(query)
	var problem *Error
	if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_metric_actual_date_range" {
		t.Fatalf("personal plan query with an actual date range returned %v", err)
	}
	query.ActualDateRange = nil
	for _, columnID := range []string{panoramaMetricActualMinutes, panoramaMetricEntryCount} {
		query.Measures[1].ColumnID = columnID
		err := validateResolvedPanoramaMetricQuery(query, kinds)
		if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_view_column" {
			t.Fatalf("personal plan metric on %s returned %v", columnID, err)
		}
	}
}

func TestPanoramaMetricPersonalPlanCursorAnchor(t *testing.T) {
	estimate := 60
	object := panoramaMetricObjectRow{NodeID: "review", MemberID: "owner", EstimateMinutes: &estimate,
		PlannedStartDate: "2026-01-05", PlannedDueDate: "2026-01-06", personalPlanScope: "workflow-pin-1"}
	match := panoramaMetricObjectMatch{}
	plan := PanoramaMetricQueryInput{Object: panoramaMetricObjectNodePersonalPlan}
	current := match.anchor(object, plan)

	changedDates := object
	changedDates.PlannedDueDate = "2026-01-07"
	if match.anchor(changedDates, plan) == current {
		t.Fatal("own date change must stale a personal plan cursor even without windowed allocation")
	}
	changedWorkflow := object
	changedWorkflow.personalPlanScope = "workflow-pin-2"
	if match.anchor(changedWorkflow, plan) == current {
		t.Fatal("a workflow migration must stale the personal plan cursor even when own plan values are the same")
	}
	object.personalPlanScope, changedDates.personalPlanScope = "", ""
	ordinary := PanoramaMetricQueryInput{Object: panoramaMetricObjectNode}
	if match.anchor(object, ordinary) != match.anchor(changedDates, ordinary) {
		t.Fatal("ordinary object cursors without a date range must retain their prior anchor semantics")
	}
}

func TestPanoramaMetricPersonalPlanAllocationOfLargeEstimate(t *testing.T) {
	estimate := math.MaxInt
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	rows := []panoramaMetricObjectRow{
		{PlannedStartDate: window.StartDate, PlannedDueDate: window.EndDate, EstimateMinutes: &estimate},
	}
	if err := allocatePanoramaMetricObjects(t.Context(), defaultTenantWorkCalendar(), rows, window); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].AllocatedMinutes, strconv.Itoa(estimate))
}
