package panorama

import (
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestAllocatePanoramaMetricObjectsCalendarWindows(t *testing.T) {
	calendar := defaultTenantWorkCalendar()
	calendar.Rules = []workCalendarRule{{Date: "2026-01-06", Working: false}}
	minutes, zero := 100, 0
	rows := []panoramaMetricObjectRow{
		{plannedStartDate: "2026-01-05", plannedDueDate: "2026-01-08", estimateMinutes: &minutes},
		{plannedStartDate: "2026-01-05", plannedDueDate: "2026-01-08", estimateMinutes: &zero},
		{plannedStartDate: "2026-01-05", plannedDueDate: "2026-01-08"},
		{plannedStartDate: "2026-01-05", estimateMinutes: &minutes},
		{plannedStartDate: "1980-01-01", plannedDueDate: "2000-01-01", estimateMinutes: &minutes},
	}
	window := &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window); err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"33.333333333333", "0", "", "", "0"} {
		assertPanoramaAllocation(t, rows[i].allocatedMinutes, expected)
	}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, nil); err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"100", "0", "", "100", "100"} {
		assertPanoramaAllocation(t, rows[i].allocatedMinutes, expected)
	}
	weekend := &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-01-10", EndDate: "2026-01-10"}
	rows = []panoramaMetricObjectRow{
		{plannedStartDate: "2026-01-10", plannedDueDate: "2026-01-11", estimateMinutes: &minutes},
		{plannedStartDate: "2026-01-09", plannedDueDate: "2026-01-11", estimateMinutes: &minutes},
	}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, weekend); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].allocatedMinutes, "50")
	assertPanoramaAllocation(t, rows[1].allocatedMinutes, "0")
}

func TestAllocatePanoramaMetricObjectsBounds(t *testing.T) {
	calendar := tenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5, 6, 7}}
	start := time.Date(1965, time.December, 20, 0, 0, 0, 0, time.UTC)
	days := maxPanoramaMetricAllocationDays
	rows := []panoramaMetricObjectRow{{plannedStartDate: start.Format(time.DateOnly),
		plannedDueDate: start.AddDate(0, 0, days-1).Format(time.DateOnly), estimateMinutes: &days}}
	window := &viewsmodel.PanoramaMetricDateRange{StartDate: "1970-01-01", EndDate: "1970-01-01"}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].allocatedMinutes, "1")
	rows[0].plannedDueDate = start.AddDate(0, 0, days).Format(time.DateOnly)
	err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window)
	var problem *errs.Error
	if !errors.As(err, &problem) || problem.Code != "panorama_metric_allocation_range_limit" {
		t.Fatalf("oversized intersecting schedule returned %v", err)
	}
	window = &viewsmodel.PanoramaMetricDateRange{StartDate: start.Format(time.DateOnly), EndDate: rows[0].plannedDueDate}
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

func TestPanoramaMetricPersonalWorkloadAllocation(t *testing.T) {
	one, zero, total := 1, 0, 3
	third := itemSchedule{StartDate: "2026-01-05", DueDate: "2026-01-07", EstimateMinutes: &one}
	noDates := itemSchedule{EstimateMinutes: &one}
	noAmount := itemSchedule{StartDate: "2026-01-05"}
	datedZero := itemSchedule{StartDate: "2026-01-05", DueDate: "2026-01-05", EstimateMinutes: &zero}
	undatedZero := itemSchedule{EstimateMinutes: &zero}
	longZero := itemSchedule{StartDate: "2000-01-01", DueDate: "2030-12-31", EstimateMinutes: &zero}
	disjoint := itemSchedule{StartDate: "2026-01-06", DueDate: "2026-01-06", EstimateMinutes: &one}
	rows := []panoramaMetricObjectRow{
		{estimateMinutes: &total, personalWorkloadSchedules: []itemSchedule{third, third, third}},
		{personalWorkloadSchedules: []itemSchedule{third, disjoint}},
		{personalWorkloadSchedules: []itemSchedule{third, noDates}},
		{personalWorkloadSchedules: []itemSchedule{noAmount, third, undatedZero}},
		{personalWorkloadSchedules: []itemSchedule{datedZero, undatedZero}},
		{personalWorkloadSchedules: []itemSchedule{noAmount, undatedZero}},
		{personalWorkloadSchedules: []itemSchedule{disjoint}},
		{personalWorkloadSchedules: []itemSchedule{third, longZero}},
	}
	calendar := defaultTenantWorkCalendar()
	window := &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-05"}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows, window); err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"1", "0.333333333333", "", "0.333333333333", "0", "", "0", "0.333333333333"} {
		assertPanoramaAllocation(t, rows[i].allocatedMinutes, expected)
	}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows[:1], nil); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].allocatedMinutes, "3")

	weekend := &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-01-10", EndDate: "2026-01-10"}
	rows[0].personalWorkloadSchedules = []itemSchedule{{StartDate: "2026-01-10", DueDate: "2026-01-11", EstimateMinutes: &one}}
	if err := allocatePanoramaMetricObjects(t.Context(), calendar, rows[:1], weekend); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].allocatedMinutes, "0.5")
}

func TestPanoramaMetricPersonalPlanAllocationOfLargeEstimate(t *testing.T) {
	estimate := math.MaxInt
	window := &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	rows := []panoramaMetricObjectRow{
		{plannedStartDate: window.StartDate, plannedDueDate: window.EndDate, estimateMinutes: &estimate},
	}
	if err := allocatePanoramaMetricObjects(t.Context(), defaultTenantWorkCalendar(), rows, window); err != nil {
		t.Fatal(err)
	}
	assertPanoramaAllocation(t, rows[0].allocatedMinutes, strconv.Itoa(estimate))
}

func TestPanoramaMemberDailyMinutesMatchTheWorkdays(t *testing.T) {
	// Friday 2026-12-04 to Tuesday 2026-12-08.
	start, end, _ := panoramaMetricAllocationDates("2026-12-04", "2026-12-08")
	days := func(first, last string, minutes int) panoramaMetricScheduleDays {
		from, until, _ := panoramaMetricAllocationDates(first, last)
		return panoramaMetricScheduleDays{start: from, end: until, minutes: minutes}
	}
	daily, err := panoramaMemberDailyMinutes(t.Context(), defaultTenantWorkCalendar(), map[string][]panoramaMetricScheduleDays{
		"over the weekend": {days("2026-12-04", "2026-12-08", 90)},
		"only a weekend":   {days("2026-12-05", "2026-12-06", 60)},
		"beyond the end":   {days("2026-12-07", "2026-12-16", 80), days("2026-12-08", "2026-12-08", 5)},
		"nothing":          nil,
	}, start, end)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]int{
		"over the weekend": {30, 0, 0, 30, 30}, "only a weekend": {0, 30, 30, 0, 0}, "beyond the end": {0, 0, 0, 10, 15}, "nothing": {0, 0, 0, 0, 0},
	}
	if !maps.EqualFunc(daily, want, slices.Equal) {
		t.Fatalf("daily minutes: %v, want %v", daily, want)
	}
}

func TestPanoramaMemberAvailableMinutes(t *testing.T) {
	parse := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	calendar := defaultTenantWorkCalendar()
	calendar.HolidayRegion = "CN"
	calendar.holidays = &planningbiz.RegionalHolidayLookup{
		Years: map[int]bool{2026: true},
		Days: map[int64]planningbiz.RegionalHolidayEntry{
			planningbiz.WorkCalendarDayNumber(parse("2026-10-01")): {Working: false, Name: "国庆节"},
			planningbiz.WorkCalendarDayNumber(parse("2026-10-10")): {Working: true, Name: "国庆节调休"},
		},
	}
	days := panoramaWorkloadTimelineDays(viewsmodel.PanoramaMetricDateRange{StartDate: "2026-10-01", EndDate: "2026-10-10"}, calendar)
	workTimes := map[string]planningbiz.MemberWorkTime{
		"part-time": {
			MemberID: "part-time",
			WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{
				{Weekday: 1, Minutes: 60}, {Weekday: 2, Minutes: 360}, {Weekday: 4, Minutes: 240},
				{Weekday: 5, Minutes: 540}, {Weekday: 6, Minutes: 120},
			},
			Absences: []planningbiz.MemberWorkTimeAbsence{
				{StartDate: "2026-10-01", EndDate: "2026-10-05", Minutes: 120}, // spans holiday + Fri + weekend + Mon
				{StartDate: "2026-10-06", EndDate: "2026-10-06", Minutes: 420}, // above Tuesday capacity
				{StartDate: "2026-10-10", EndDate: "2026-10-10", Minutes: 0},   // Saturday comp workday off
			},
		},
		"same-as-org": {
			MemberID:        "same-as-org",
			WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{},
			Absences: []planningbiz.MemberWorkTimeAbsence{
				{StartDate: "2026-10-03", EndDate: "2026-10-04", Minutes: 0},   // weekend only
				{StartDate: "2026-10-06", EndDate: "2026-10-06", Minutes: 600}, // capped to 480
			},
		},
	}
	got := panoramaMemberAvailableMinutes(days, workTimes, []string{"part-time", "same-as-org", "default"})
	wantPartTime := []int{0, 120, 0, 0, 60, 360, 0, 240, 540, 0} // 2026-10-01 to 2026-10-10
	if !slices.Equal(got["part-time"], wantPartTime) {
		t.Fatalf("part-time overrides = %v, want %v", got["part-time"], wantPartTime)
	}
	if got["same-as-org"] != nil || got["default"] != nil {
		t.Fatalf("members matching org calendar must omit overrides: %+v", got)
	}
}
