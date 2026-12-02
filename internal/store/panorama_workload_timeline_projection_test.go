package store

import (
	"errors"
	"testing"
)

func TestPanoramaWorkloadTimelineUsesActualSegments(t *testing.T) {
	input := PanoramaWorkloadTimelineInput{DateRange: PanoramaMetricDateRange{StartDate: "2026-12-08", EndDate: "2026-12-09"}}
	alloc, estimate, minutes, zero := "0", 60, 30, 0
	row := panoramaWorkloadTimelineRow{kind: "node", panoramaMetricObjectRow: panoramaMetricObjectRow{
		EstimateMinutes: &estimate, AllocatedMinutes: &alloc, personalWorkloadHasResidual: true,
		personalWorkloadSchedules: []Schedule{
			{StartDate: "2026-12-07", DueDate: "2026-12-07", EstimateMinutes: &minutes},
			{StartDate: "2026-12-10", DueDate: "2026-12-10", EstimateMinutes: &minutes},
			{StartDate: "2026-12-07", DueDate: "2026-12-10", EstimateMinutes: &zero},
		},
	}}
	segments, scheduled, err := panoramaWorkloadTimelineSegments(t.Context(), input, row, 1)
	if err != nil || scheduled || len(segments) != 0 {
		t.Fatalf("a disjoint workload acquired a false segment from its envelope: %+v, %v, %v", segments, scheduled, err)
	}
	row.personalWorkloadHasResidual = false
	row.personalWorkloadSchedules = []Schedule{
		{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: &minutes},
		{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: &minutes},
		{StartDate: "2026-12-09", DueDate: "2026-12-09"},
	}
	segments, scheduled, err = panoramaWorkloadTimelineSegments(t.Context(), input, row, 1)
	if err != nil || !scheduled || len(segments) != 1 {
		t.Fatalf("known overlapping estimates must form a single segment: %+v, %v, %v", segments, scheduled, err)
	}
	segment := segments[0]
	if segment.StartDate != "2026-12-07" || segment.DisplayStartDate != "2026-12-08" || segment.DisplayDueDate != "2026-12-08" ||
		segment.EstimatedMinutes == nil || *segment.EstimatedMinutes != 60 {
		t.Fatalf("wrong clipped segment: %+v", segment)
	}

	input.IncludeUnscheduled = true
	_, _, err = panoramaWorkloadTimelineSegments(t.Context(), input, row, 1)
	assertPanoramaTimelineError(t, err, "panorama_workload_timeline_limit")
	segments, scheduled, err = panoramaWorkloadTimelineSegments(t.Context(), input, row, 2)
	if err != nil || !scheduled || len(segments) != 2 || segments[1].EstimatedMinutes != nil || segments[1].DisplayStartDate != "2026-12-09" {
		t.Fatalf("dated-only segment did not survive the incomplete option: %+v, %v, %v", segments, scheduled, err)
	}
}

func TestPanoramaWorkloadTimelineIncludesOnlyRelevantIncompleteSegments(t *testing.T) {
	input := PanoramaWorkloadTimelineInput{IncludeUnscheduled: true,
		DateRange: PanoramaMetricDateRange{StartDate: "2026-12-08", EndDate: "2026-12-09"}}
	minutes := 30
	row := panoramaWorkloadTimelineRow{kind: "node", panoramaMetricObjectRow: panoramaMetricObjectRow{
		personalWorkloadHasResidual: true, personalWorkloadResidualSynthetic: true,
		personalWorkloadSchedules: []Schedule{
			{DueDate: "2026-12-07", EstimateMinutes: &minutes},
			{StartDate: "2026-12-10", EstimateMinutes: &minutes},
			{DueDate: "2026-12-08", EstimateMinutes: &minutes},
			{StartDate: "2026-12-07", DueDate: "2026-12-10"},
		},
	}}
	segments, scheduled, err := panoramaWorkloadTimelineSegments(t.Context(), input, row, 1)
	if err != nil || scheduled || len(segments) != 1 {
		t.Fatalf("partial plans should use known bounds and omit synthetic residual: %+v, %v, %v", segments, scheduled, err)
	}
	if segment := segments[0]; segment.DueDate != "2026-12-08" || segment.StartDate != "" || segment.DisplayStartDate != "" || segment.DisplayDueDate != "" {
		t.Fatalf("partial plan was given artificial display dates: %+v", segment)
	}
}

func TestPanoramaWorkloadTimelinePageSummariesAndState(t *testing.T) {
	input := PanoramaWorkloadTimelineInput{Limit: 1, IncludeUnscheduled: true,
		DateRange: PanoramaMetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-09"}}
	calendar := defaultTenantWorkCalendar()
	calendar.Revision = 2
	calendar.Rules = []WorkCalendarRule{{Date: "2026-12-08", Working: false}}
	revision := PanoramaReadRevision("fixture-read-revision")
	sources := []panoramaQuerySource{{project: Project{ID: "project", Name: "Project"}}}
	minutes := 60
	item := func(member, id, start string, allocated *string) panoramaWorkloadTimelineRow {
		return panoramaWorkloadTimelineRow{kind: "subtask", panoramaMetricObjectRow: panoramaMetricObjectRow{
			RecordID: id, ParentRecordID: "parent", MemberID: member, ProjectID: "project", EstimateMinutes: &minutes,
			PlannedStartDate: start, PlannedDueDate: start, AllocatedMinutes: allocated,
		}}
	}
	first, second, third := "0.333333333333", "0.666666666667", "2"
	unscheduled := item("a", "item-a-unscheduled", "", nil)
	unscheduled.EstimateMinutes = nil
	unscheduled.workloadUnscheduled = true
	rows := []panoramaWorkloadTimelineRow{
		item("b", "item-b", "2026-12-07", &third),
		unscheduled,
		item("a", "item-a-incomplete", "", nil),
		item("a", "item-a-later", "2026-12-09", &second),
		item("a", "item-a-first", "2026-12-07", &first),
	}
	labels := map[string]string{"a": "A", "b": "B"}
	render := func(query PanoramaWorkloadTimelineInput, scope, state string) (WorkloadTimelinePage, error) {
		t.Helper()
		return renderPanoramaWorkloadTimeline(t.Context(), query, PanoramaReadRevision(string(revision)+state), sources, rows, labels, calendar, scope)
	}
	page, err := render(input, "scope", "authorization")
	if err != nil || len(page.Items) != 1 || page.Items[0].RecordID != "item-a-first" || page.NextCursor == "" {
		t.Fatalf("bad first cursor page: %+v, %v", page, err)
	}
	if len(page.Days) != 3 || page.Days[1].Working || len(page.Members) != 1 ||
		page.Members[0].Name != "A" || page.Members[0].ScheduledCount != 2 || page.Members[0].IncompleteCount != 1 ||
		page.Members[0].UnscheduledCount != 1 || page.Members[0].AllocatedMinutes == nil || *page.Members[0].AllocatedMinutes != "1" {
		t.Fatalf("page missed the work calendar or complete summary for its visible member: %+v", page)
	}
	input.Cursor = page.NextCursor
	next, err := render(input, "scope", "authorization")
	if err != nil || len(next.Items) != 1 || next.Items[0].RecordID != "item-a-later" {
		t.Fatalf("cursor failed to advance to the second item: %+v, %v", next, err)
	}
	later := input
	later.Cursor, later.Limit = next.NextCursor, 2
	lastForA, err := render(later, "scope", "authorization")
	if err != nil || len(lastForA.Items) != 2 || lastForA.Items[0].ScheduleStatus != timelineIncomplete ||
		lastForA.Items[1].ScheduleStatus != timelineUnscheduled {
		t.Fatalf("incomplete and unscheduled work was out of order: %+v, %v", lastForA, err)
	}
	blank := lastForA.Items[1]
	if blank.Segments == nil || len(blank.Segments) != 0 || blank.EstimatedMinutes != nil || blank.AllocatedMinutes != nil ||
		blank.PlannedStartDate != "" || blank.PlannedDueDate != "" {
		t.Fatalf("unscheduled work invented time or segments: %+v", blank)
	}
	withoutBlank := input
	withoutBlank.Cursor, withoutBlank.IncludeUnscheduled = "", false
	filtered, err := render(withoutBlank, "filtered", "authorization")
	if err != nil || len(filtered.Members) != 1 || filtered.Members[0].UnscheduledCount != 0 {
		t.Fatalf("unscheduled workload must be opt-in: %+v, %v", filtered, err)
	}
	_, err = render(input, "different query", "authorization")
	assertPanoramaTimelineError(t, err, "invalid_cursor")
	_, err = render(input, "scope", "updated authorization")
	assertPanoramaTimelineError(t, err, "stale_query_cursor")

	labels["b"] = "Changed B"
	_, err = render(input, "scope", "authorization")
	assertPanoramaTimelineError(t, err, "stale_query_cursor")
}

func assertPanoramaTimelineError(t *testing.T, err error, code string) {
	t.Helper()
	var domain *Error
	if !errors.As(err, &domain) || domain.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

func TestPanoramaWorkloadRevisionFollowsEffectiveSourcesAndPreferences(t *testing.T) {
	actor := Principal{TenantID: "tenant", MemberID: "member"}
	input := PanoramaWorkloadTimelineInput{Scope: "personal"}
	sources := []panoramaQuerySource{{source: PanoramaViewSource{ProjectID: "project", TypeID: "task"}, configRevision: 4}}
	read := func(requested, effective PanoramaWorkloadTimelineInput) (string, PanoramaReadRevision) {
		t.Helper()
		scope, revision, err := panoramaWorkloadTimelineFingerprints(actor, "view", sources, requested, effective)
		if err != nil {
			t.Fatal(err)
		}
		return scope, revision
	}
	originalScope, original := read(input, input)
	sources[0].configRevision++
	if _, revision := read(input, input); len(original) != 64 || revision != original {
		t.Fatal("raw source revision changed the workload read version")
	}
	saved := input
	saved.UseViewDefaults = true
	if scope, revision := read(saved, saved); scope == originalScope || revision != original {
		t.Fatal("equivalent defaults did not share a read revision or kept the same cursor scope")
	}
	saved.IncludeUnscheduled = true
	if _, revision := read(input, saved); revision == original {
		t.Fatal("effective preference change did not affect the workload revision")
	}
}
