package store

import (
	"maps"
	"testing"
)

func TestPanoramaMetricPersonalWorkloadQuery(t *testing.T) {
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-05"}
	query := PanoramaMetricQueryInput{
		Object: panoramaMetricObjectNodePersonalWorkload, DateRange: window,
		Measures: []PanoramaMetricMeasure{{ID: "workload", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	kinds := panoramaMetricKinds(PanoramaView{}, nil, query)
	planKinds := panoramaMetricKinds(PanoramaView{}, nil, PanoramaMetricQueryInput{Object: panoramaMetricObjectNodePersonalPlan})
	if !maps.Equal(kinds, planKinds) {
		t.Fatalf("unexpected personal workload metric columns: %v", kinds)
	}
	if err := validateResolvedPanoramaMetricQuery(query, kinds); err != nil {
		t.Fatal(err)
	}
	query.ActualDateRange = window
	if err := validateResolvedPanoramaMetricQuery(query, kinds); err == nil {
		t.Fatal("personal workload cannot use the actual work-time ledger")
	}
}

func TestPanoramaMetricPersonalWorkloadAllocation(t *testing.T) {
	one, zero, total := 1, 0, 3
	third := Schedule{StartDate: "2026-01-05", DueDate: "2026-01-07", EstimateMinutes: &one}
	noDates := Schedule{EstimateMinutes: &one}
	noAmount := Schedule{StartDate: "2026-01-05"}
	datedZero := Schedule{StartDate: "2026-01-05", DueDate: "2026-01-05", EstimateMinutes: &zero}
	undatedZero := Schedule{EstimateMinutes: &zero}
	longZero := Schedule{StartDate: "2000-01-01", DueDate: "2030-12-31", EstimateMinutes: &zero}
	disjoint := Schedule{StartDate: "2026-01-06", DueDate: "2026-01-06", EstimateMinutes: &one}
	rows := []panoramaMetricObjectRow{
		{EstimateMinutes: &total, personalWorkloadSchedules: []Schedule{third, third, third}},
		{personalWorkloadSchedules: []Schedule{third, disjoint}},
		{personalWorkloadSchedules: []Schedule{third, noDates}},
		{personalWorkloadSchedules: []Schedule{noAmount, third, undatedZero}},
		{personalWorkloadSchedules: []Schedule{datedZero, undatedZero}},
		{personalWorkloadSchedules: []Schedule{noAmount, undatedZero}},
		{personalWorkloadSchedules: []Schedule{disjoint}},
		{personalWorkloadSchedules: []Schedule{third, longZero}},
	}
	calendar := defaultTenantWorkCalendar()
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-05"}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window); err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"1", "0.333333333333", "", "0.333333333333", "0", "", "0", "0.333333333333"} {
		assertPanoramaAllocation(t, rows[i].AllocatedMinutes, expected)
	}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows[:1], nil); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].AllocatedMinutes, "3")

	weekend := &PanoramaMetricDateRange{StartDate: "2026-01-10", EndDate: "2026-01-10"}
	rows[0].personalWorkloadSchedules = []Schedule{{StartDate: "2026-01-10", DueDate: "2026-01-11", EstimateMinutes: &one}}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows[:1], weekend); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].AllocatedMinutes, "0.5")
}

func TestPanoramaMetricPersonalWorkloadCursorAnchor(t *testing.T) {
	estimate := 60
	first := Schedule{StartDate: "2026-01-05", DueDate: "2026-01-05", EstimateMinutes: &estimate}
	second := Schedule{StartDate: "2026-01-06", DueDate: "2026-01-06", EstimateMinutes: &estimate}
	row := panoramaMetricObjectRow{
		NodeID: "review", MemberID: "owner", personalPlanScope: "workflow-pin",
		personalWorkloadSchedules: []Schedule{first, second},
	}
	match := panoramaMetricObjectMatch{}
	query := PanoramaMetricQueryInput{Object: panoramaMetricObjectNodePersonalWorkload,
		DateRange: &PanoramaMetricDateRange{StartDate: first.StartDate, EndDate: first.DueDate}}
	anchor := match.anchor(row, query)
	changed := row
	changed.personalWorkloadSchedules = []Schedule{second, {StartDate: "2026-01-05"}, first}
	if match.anchor(changed, query) != anchor {
		t.Fatal("component order and unknown minutes must not change the contribution anchor")
	}
	changed.personalWorkloadSchedules[2].DueDate = "2026-01-06"
	if match.anchor(changed, query) == anchor {
		t.Fatal("a changed component schedule must change the windowed contribution anchor")
	}
	query.DateRange = nil
	if match.anchor(changed, query) != match.anchor(row, query) {
		t.Fatal("component dates must not change an unwindowed anchor with unchanged projected values")
	}
}
