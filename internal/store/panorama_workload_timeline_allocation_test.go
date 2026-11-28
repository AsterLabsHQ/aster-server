package store

import "testing"

func TestPanoramaWorkloadTimelinePrunesOnlyKnownDisjointPlanParts(t *testing.T) {
	const monday, tuesday, wednesday = "2026-12-07", "2026-12-08", "2026-12-09"
	window := PanoramaMetricDateRange{StartDate: tuesday, EndDate: tuesday}
	outside := Schedule{DueDate: monday, EstimateMinutes: dynamicMinutes(10)}
	inside := Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: dynamicMinutes(20)}
	unknown := Schedule{DueDate: wednesday, EstimateMinutes: dynamicMinutes(10)}
	rows := []panoramaMetricObjectRow{
		{personalWorkloadSchedules: []Schedule{outside, inside}},
		{personalWorkloadSchedules: []Schedule{unknown, inside}},
	}
	if err := allocatePanoramaWorkloadTimelineRows(t.Context(), defaultTenantWorkCalendar(), rows, window); err != nil {
		t.Fatal(err)
	}
	if rows[0].AllocatedMinutes == nil || *rows[0].AllocatedMinutes != "20" || rows[1].AllocatedMinutes != nil {
		t.Fatalf("wrong timeline allocation with disjoint or potentially overlapping incomplete estimates: %+v", rows)
	}
	if len(rows[0].personalWorkloadSchedules) != 2 || !rows[0].personalWorkloadSchedules[0].equal(&outside) {
		t.Fatal("timeline allocation changed the original projected schedule components")
	}
	if err := allocatePanoramaMetricObjects(t.Context(), defaultTenantWorkCalendar(), rows, &window); err != nil {
		t.Fatal(err)
	}
	if rows[0].AllocatedMinutes != nil {
		t.Fatal("timeline pruning changed the original metric allocator")
	}
}
