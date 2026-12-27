package metrics

import (
	"errors"
	"maps"
	"net/http"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
)

func TestPanoramaMetricPersonalPlanQuery(t *testing.T) {
	window := &PanoramaMetricDateRange{StartDate: "2026-01-05", EndDate: "2026-01-06"}
	query := metricsquery.PanoramaMetricQueryInput{
		Object:     panoramaMetricObjectNodePersonalPlan,
		DateRange:  window,
		Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: panoramaMetricMemberID}},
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

func TestPanoramaMetricDateDimensionValidation(t *testing.T) {
	count := []PanoramaMetricMeasure{{ID: "count", Operation: "count"}}
	kinds := map[string]string{
		"due":   "date",
		"phase": "select",
		"label": "text",
		"score": "number",
		"flag":  "boolean",
	}

	// Valid combinations across built-in date properties and custom date columns.
	for _, dim := range []metricsquery.PanoramaMetricDimension{
		{Kind: "column", ColumnID: "due"},
		{Kind: "column", ColumnID: "due", Granularity: "day"},
		{Kind: "column", ColumnID: "due", Granularity: "week"},
		{Kind: "column", ColumnID: "due", Granularity: "month"},
		{Kind: "column", ColumnID: "due", Granularity: "quarter"},
		{Kind: "property", Property: "created_at"},
		{Kind: "property", Property: "created_at", Granularity: "week"},
		{Kind: "property", Property: "updated_at", Granularity: "month"},
		{Kind: "property", Property: "start_date", Granularity: "quarter"},
		{Kind: "property", Property: "due_date", Granularity: "day"},
	} {
		input := metricsquery.PanoramaMetricQueryInput{Dimensions: []metricsquery.PanoramaMetricDimension{dim}, Measures: count}
		normalized, err := configengine.NormalizePanoramaMetricQuery(input)
		if err != nil {
			t.Fatalf("configengine rejected valid date dimension %+v: %v", dim, err)
		}
		planNormalized, err := normalizePanoramaMetricQueryShape(input)
		if err != nil {
			t.Fatalf("plan rejected valid date dimension %+v: %v", dim, err)
		}
		if normalized.Object != "work_item" || planNormalized.Object != "work_item" {
			t.Fatalf("omitted metric object must normalize to work_item: config=%q, plan=%q", normalized.Object, planNormalized.Object)
		}
		if _, _, err := resolvePanoramaMetricColumns(normalized, kinds); err != nil {
			t.Fatalf("resolve rejected valid date dimension %+v: %v", dim, err)
		}
		if _, _, err := resolvePanoramaMetricColumns(planNormalized, kinds); err != nil {
			t.Fatalf("resolve rejected plan-normalized date dimension %+v: %v", dim, err)
		}
	}

	// Invalid shapes rejected by both configengine and data normalization with 400 invalid_panorama_metric_query.
	invalidShapes := []metricsquery.PanoramaMetricQueryInput{
		{Dimensions: []metricsquery.PanoramaMetricDimension{}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "project"}, {Kind: "project"}}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "phase"}, {Kind: "column", ColumnID: "due"}, {Kind: "column", ColumnID: "flag"}, {Kind: "column", ColumnID: "score"}}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "project", Granularity: "week"}}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: "due", Granularity: "year"}}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "property", Property: "completed_at", Granularity: "month"}}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "property", Property: "created_at", ColumnID: "due"}}, Measures: count},
		{Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: "due", Property: "created_at"}}, Measures: count},
		{Object: panoramaMetricObjectNode, Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "property", Property: "created_at", Granularity: "week"}}, Measures: count},
	}
	for _, input := range invalidShapes {
		for _, check := range []func(metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricQueryInput, error){
			configengine.NormalizePanoramaMetricQuery,
			normalizePanoramaMetricQueryShape,
		} {
			_, err := check(input)
			var problem *errs.Error
			if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_metric_query" {
				t.Fatalf("invalid date dimension %+v returned %v; want 400 invalid_panorama_metric_query", input.Dimensions, err)
			}
		}
	}

	// Granularity on readable non-date columns returns 400 invalid_panorama_metric_query.
	for _, columnID := range []string{"phase", "label", "score", "flag"} {
		input := metricsquery.PanoramaMetricQueryInput{
			Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: columnID, Granularity: "week"}},
			Measures:   count,
		}
		_, _, err := resolvePanoramaMetricColumns(input, kinds)
		var problem *errs.Error
		if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_metric_query" {
			t.Fatalf("granularity on non-date column %q returned %v; want 400 invalid_panorama_metric_query", columnID, err)
		}
	}

	// Hidden or unknown columns keep returning 400 invalid_panorama_view_column even when granularity is set.
	hidden := metricsquery.PanoramaMetricQueryInput{
		Dimensions: []metricsquery.PanoramaMetricDimension{{Kind: "column", ColumnID: "secret_date", Granularity: "month"}},
		Measures:   count,
	}
	_, _, err := resolvePanoramaMetricColumns(hidden, kinds)
	var problem *errs.Error
	if !errors.As(err, &problem) || problem.Status != http.StatusBadRequest || problem.Code != "invalid_panorama_view_column" {
		t.Fatalf("granularity on unreadable column returned %v; want 400 invalid_panorama_view_column", err)
	}
}

func TestPanoramaMetricDateBucketKeysAndRanges(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}

	// Weeks start on Monday, including across the turn of the year.
	weekCases := []struct {
		date string
		want string
	}{
		{"2025-12-28", "2025-12-22"}, // Sunday
		{"2025-12-29", "2025-12-29"}, // Monday
		{"2025-12-31", "2025-12-29"}, // Wednesday
		{"2026-01-01", "2025-12-29"}, // Thursday in next calendar year
		{"2026-01-04", "2025-12-29"}, // Sunday in next calendar year
		{"2026-01-05", "2026-01-05"}, // Monday
		{"2027-01-01", "2026-12-28"}, // Friday of ISO 2026-W53
		{"2027-01-03", "2026-12-28"}, // Sunday of ISO 2026-W53
		{"2027-01-04", "2027-01-04"}, // Monday of ISO 2027-W01
	}
	for _, tc := range weekCases {
		day, err := time.Parse(time.DateOnly, tc.date)
		if err != nil {
			t.Fatal(err)
		}
		if got := dateBucketKey(day, "week"); got != tc.want {
			t.Fatalf("week bucket for %s = %s, want %s", tc.date, got, tc.want)
		}
	}

	// Quarters start on Jan 1, Apr 1, Jul 1, Oct 1.
	quarterCases := []struct {
		date string
		want string
	}{
		{"2026-01-01", "2026-01-01"},
		{"2026-03-31", "2026-01-01"},
		{"2026-04-01", "2026-04-01"},
		{"2026-06-30", "2026-04-01"},
		{"2026-07-01", "2026-07-01"},
		{"2026-09-30", "2026-07-01"},
		{"2026-10-01", "2026-10-01"},
		{"2026-12-31", "2026-10-01"},
	}
	for _, tc := range quarterCases {
		day, err := time.Parse(time.DateOnly, tc.date)
		if err != nil {
			t.Fatal(err)
		}
		if got := dateBucketKey(day, "quarter"); got != tc.want {
			t.Fatalf("quarter bucket for %s = %s, want %s", tc.date, got, tc.want)
		}
	}

	// Zone shift around midnight crosses day, month, quarter, and week boundaries.
	newYearEveUTC := time.Date(2025, 12, 31, 16, 30, 0, 0, time.UTC)
	if got := dateBucketKeyInZone(newYearEveUTC, time.UTC, "day"); got != "2025-12-31" {
		t.Fatalf("UTC day = %s, want 2025-12-31", got)
	}
	if got := dateBucketKeyInZone(newYearEveUTC, shanghai, "day"); got != "2026-01-01" {
		t.Fatalf("Asia/Shanghai day = %s, want 2026-01-01", got)
	}
	if got := dateBucketKeyInZone(newYearEveUTC, shanghai, "month"); got != "2026-01-01" {
		t.Fatalf("Asia/Shanghai month = %s, want 2026-01-01", got)
	}
	if got := dateBucketKeyInZone(newYearEveUTC, shanghai, "quarter"); got != "2026-01-01" {
		t.Fatalf("Asia/Shanghai quarter = %s, want 2026-01-01", got)
	}
	if got := dateBucketKeyInZone(newYearEveUTC, losAngeles, "quarter"); got != "2025-10-01" {
		t.Fatalf("America/Los_Angeles quarter = %s, want 2025-10-01", got)
	}

	sundayNightUTC := time.Date(2026, 1, 4, 16, 30, 0, 0, time.UTC)
	if got := dateBucketKeyInZone(sundayNightUTC, time.UTC, "week"); got != "2025-12-29" {
		t.Fatalf("UTC week = %s, want 2025-12-29", got)
	}
	if got := dateBucketKeyInZone(sundayNightUTC, shanghai, "week"); got != "2026-01-05" {
		t.Fatalf("Asia/Shanghai week = %s, want 2026-01-05", got)
	}

	// Drilldown bucket bounds and canonical start-day validation.
	rangeCases := []struct {
		key, gran      string
		wantStart, end string
		wantOK         bool
	}{
		{"2026-01-15", "day", "2026-01-15", "2026-01-15", true},
		{"2026-01-15", "", "2026-01-15", "2026-01-15", true},
		{"2025-12-29", "week", "2025-12-29", "2026-01-04", true},
		{"2025-12-31", "week", "", "", false}, // Wednesday is not a Monday bucket key
		{"2024-02-01", "month", "2024-02-01", "2024-02-29", true},
		{"2026-02-01", "month", "2026-02-01", "2026-02-28", true},
		{"2026-02-15", "month", "", "", false},
		{"2026-10-01", "quarter", "2026-10-01", "2026-12-31", true},
		{"2026-02-01", "quarter", "", "", false},
	}
	for _, tc := range rangeCases {
		start, end, ok := dateBucketRange(tc.key, tc.gran)
		if ok != tc.wantOK || start != tc.wantStart || end != tc.end {
			t.Fatalf("dateBucketRange(%q, %q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.key, tc.gran, start, end, ok, tc.wantStart, tc.end, tc.wantOK)
		}
	}
}
