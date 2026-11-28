package store

import (
	"errors"
	"testing"
	"time"
)

func TestAllocatePanoramaMetricObjectsCalendarWindows(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []WorkCalendarRule{{Date: "2026-01-06", Working: false}}
	minutes, zero := 100, 0
	rows := []panoramaMetricObjectRow{
		{PlannedStartDate: "2026-01-05", PlannedDueDate: "2026-01-08", EstimateMinutes: &minutes},
		{PlannedStartDate: "2026-01-05", PlannedDueDate: "2026-01-08", EstimateMinutes: &zero},
		{PlannedStartDate: "2026-01-05", PlannedDueDate: "2026-01-08"},
		{PlannedStartDate: "2026-01-05", EstimateMinutes: &minutes},
		{PlannedStartDate: "1980-01-01", PlannedDueDate: "2000-01-01", EstimateMinutes: &minutes},
	}
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window); err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"33.333333333333", "0", "", "", "0"} {
		assertPanoramaAllocation(t, rows[i].AllocatedMinutes, expected)
	}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, nil); err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"100", "0", "", "100", "100"} {
		assertPanoramaAllocation(t, rows[i].AllocatedMinutes, expected)
	}
	weekend := &PanoramaMetricDateRange{StartDate: "2026-01-10", EndDate: "2026-01-10"}
	rows = []panoramaMetricObjectRow{
		{PlannedStartDate: "2026-01-10", PlannedDueDate: "2026-01-11", EstimateMinutes: &minutes},
		{PlannedStartDate: "2026-01-09", PlannedDueDate: "2026-01-11", EstimateMinutes: &minutes},
	}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, weekend); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].AllocatedMinutes, "50")
	assertPanoramaAllocation(t, rows[1].AllocatedMinutes, "0")
}

func TestAllocatePanoramaMetricObjectsBounds(t *testing.T) {
	calendar := TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5, 6, 7}}
	start := time.Date(1965, time.December, 20, 0, 0, 0, 0, time.UTC)
	days := maxPanoramaMetricAllocationDays
	rows := []panoramaMetricObjectRow{{PlannedStartDate: start.Format(time.DateOnly),
		PlannedDueDate: start.AddDate(0, 0, days-1).Format(time.DateOnly), EstimateMinutes: &days}}
	window := &PanoramaMetricDateRange{StartDate: "1970-01-01", EndDate: "1970-01-01"}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].AllocatedMinutes, "1")
	rows[0].PlannedDueDate = start.AddDate(0, 0, days).Format(time.DateOnly)
	err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window)
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "panorama_metric_allocation_range_limit" {
		t.Fatalf("oversized intersecting schedule returned %v", err)
	}
	window = &PanoramaMetricDateRange{StartDate: start.Format(time.DateOnly), EndDate: rows[0].PlannedDueDate}
	err = allocatePanoramaMetricObjects(t.Context(), calendar, nil, window)
	if !errors.As(err, &problem) || problem.Code != "invalid_panorama_metric_date_range" {
		t.Fatalf("oversized request window returned %v", err)
	}
}

func assertPanoramaAllocation(t *testing.T, value *string, expected string) {
	t.Helper()
	if expected == "" && value == nil || value != nil && *value == expected {
		return
	}
	if value == nil {
		t.Fatalf("allocation is missing, want %s", expected)
	}
	t.Fatalf("allocation is %q, want %q", *value, expected)
}
