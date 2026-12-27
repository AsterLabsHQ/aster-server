package panorama

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
)

func intPtr(value int) *int { return &value }

func assertPanoramaError(t *testing.T, err error, code string) {
	t.Helper()
	if !errs.HasCode(err, code) {
		t.Fatalf("expected error code %q, got %v", code, err)
	}
}

func TestPanoramaRecordReadRevisionFollowsEffectiveState(t *testing.T) {
	view := storedPanoramaView{ID: "portfolio", Sort: "title_asc"}
	visible := []panoramaRecordReadSource{{ProjectID: "project", TypeID: "task"}}
	revision := func() panoramaquery.ReadRevision {
		t.Helper()
		got, err := panoramaRecordReadRevision("scope", view, visible, ViewOperations{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	initial := revision()
	view.Sources = []viewSource{{ProjectID: "hidden", TypeID: "task"}}
	if len(initial) != 64 || revision() != initial {
		t.Fatal("raw view changes altered the effective read revision")
	}
	visible[0].Mappings = []panoramaRecordReadMapping{{ColumnID: "label", FieldID: "title", Kind: "text"}}
	if revision() == initial {
		t.Fatal("effective source mapping did not alter the read revision")
	}
}

func TestPanoramaRecordCursorOmitsDatabaseRevisions(t *testing.T) {
	const workItem = "019232bc-0080-7000-8002-000000000001"
	row := panoramaQueryRow{}
	row.item.ID, row.item.CreatedAt = workItem, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	order := panoramaQueryOrderFor("created_asc")
	state := strings.Repeat("a", 64)
	raw, err := encodePanoramaViewCursor("scope", state, order, false, row, "project")
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["v"] != nil || wire["viewRevision"] != nil || wire["configRevision"] != nil {
		t.Fatalf("cursor contains a database revision: %s", data)
	}
	cursor, err := decodePanoramaViewCursor(raw, "scope", state, order, false)
	if err != nil || cursor.ID != workItem {
		t.Fatalf("round-trip cursor = %+v, %v", cursor, err)
	}
	if _, err := decodePanoramaViewCursor(raw, "scope", strings.Repeat("b", 64), order, false); !errs.HasCode(err, "stale_query_cursor") {
		t.Fatalf("expected stale_query_cursor, got %v", err)
	}
	if _, err := decodePanoramaViewCursor(raw, "scope", state, panoramaQueryOrderFor("title_asc"), false); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("time anchor accepted for title ordering: %v", err)
	}
	if _, err := decodePanoramaViewCursor(raw, "scope", state, order, true); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("time anchor accepted for operations: %v", err)
	}
	titleOrder := panoramaQueryOrderFor("title_asc")
	row.titleKey = "record"
	raw, err = encodePanoramaViewCursor("scope", state, titleOrder, false, row, "project")
	if err != nil {
		t.Fatal(err)
	}
	cursor, err = decodePanoramaViewCursor(raw, "scope", state, titleOrder, false)
	if err != nil || cursor.Title == nil || *cursor.Title != row.titleKey || cursor.At != nil || cursor.Anchor != "" {
		t.Fatalf("unexpected title anchor %+v, %v", cursor, err)
	}
	raw, err = encodePanoramaViewCursor("scope", state, order, true, row, "project")
	if err != nil {
		t.Fatal(err)
	}
	cursor, err = decodePanoramaViewCursor(raw, "scope", state, order, true)
	if err != nil || cursor.Anchor != panoramaAnchorChecksum(row) || cursor.At != nil || cursor.Title != nil {
		t.Fatalf("unexpected operation anchor %+v, %v", cursor, err)
	}
	if _, err := decodePanoramaViewCursor(raw, "scope", state, order, false); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("operation anchor accepted for a basic query: %v", err)
	}
}

func TestPanoramaWorkloadTimelinePrunesOnlyKnownDisjointPlanParts(t *testing.T) {
	const monday, tuesday, wednesday = "2026-12-07", "2026-12-08", "2026-12-09"
	window := panoramaquery.MetricDateRange{StartDate: tuesday, EndDate: tuesday}
	outside := itemSchedule{DueDate: monday, EstimateMinutes: intPtr(10)}
	inside := itemSchedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: intPtr(20)}
	unknown := itemSchedule{DueDate: wednesday, EstimateMinutes: intPtr(10)}
	rows := []panoramaMetricObjectRow{
		{personalWorkloadSchedules: []itemSchedule{outside, inside}},
		{personalWorkloadSchedules: []itemSchedule{unknown, inside}},
	}
	if err := allocatePanoramaWorkloadTimelineRows(t.Context(), defaultTenantWorkCalendar(), rows, window); err != nil {
		t.Fatal(err)
	}
	if rows[0].allocatedMinutes == nil || *rows[0].allocatedMinutes != "20" || rows[1].allocatedMinutes != nil {
		t.Fatalf("wrong timeline allocation with disjoint or potentially overlapping incomplete estimates: %+v", rows)
	}
	if len(rows[0].personalWorkloadSchedules) != 2 || rows[0].personalWorkloadSchedules[0].DueDate != outside.DueDate {
		t.Fatal("timeline allocation changed the original projected schedule components")
	}
	if err := allocatePanoramaMetricObjects(t.Context(), defaultTenantWorkCalendar(), rows, &window); err != nil {
		t.Fatal(err)
	}
	if rows[0].allocatedMinutes != nil {
		t.Fatal("timeline pruning changed the original metric allocator")
	}
}

func TestPanoramaWorkloadTimelineUsesActualSegments(t *testing.T) {
	input := panoramaquery.WorkloadTimelineInput{DateRange: panoramaquery.MetricDateRange{StartDate: "2026-12-08", EndDate: "2026-12-09"}}
	alloc, estimate, minutes, zero := "0", 60, 30, 0
	row := panoramaWorkloadTimelineRow{kind: "node", panoramaMetricObjectRow: panoramaMetricObjectRow{
		estimateMinutes: &estimate, allocatedMinutes: &alloc, personalWorkloadHasResidual: true,
		personalWorkloadSchedules: []itemSchedule{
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
	row.personalWorkloadSchedules = []itemSchedule{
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
	assertPanoramaError(t, err, "panorama_workload_timeline_limit")
	segments, scheduled, err = panoramaWorkloadTimelineSegments(t.Context(), input, row, 2)
	if err != nil || !scheduled || len(segments) != 2 || segments[1].EstimatedMinutes != nil || segments[1].DisplayStartDate != "2026-12-09" {
		t.Fatalf("dated-only segment did not survive the incomplete option: %+v, %v, %v", segments, scheduled, err)
	}
}

func TestPanoramaWorkloadTimelineIncludesOnlyRelevantIncompleteSegments(t *testing.T) {
	input := panoramaquery.WorkloadTimelineInput{
		IncludeUnscheduled: true,
		DateRange:          panoramaquery.MetricDateRange{StartDate: "2026-12-08", EndDate: "2026-12-09"},
	}
	minutes := 30
	row := panoramaWorkloadTimelineRow{kind: "node", panoramaMetricObjectRow: panoramaMetricObjectRow{
		personalWorkloadHasResidual: true, personalWorkloadResidualSynthetic: true,
		personalWorkloadSchedules: []itemSchedule{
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
	input := panoramaquery.WorkloadTimelineInput{
		Limit: 1, IncludeUnscheduled: true,
		DateRange: panoramaquery.MetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-09"},
	}
	calendar := defaultTenantWorkCalendar()
	calendar.Revision = 2
	calendar.Rules = []workCalendarRule{{Date: "2026-12-08", Working: false}}
	revision := panoramaquery.ReadRevision("fixture-read-revision")
	sources := []panoramaQuerySource{{project: panoramaquery.Project{ID: "project", Name: "Project"}}}
	minutes := 60
	item := func(member, id, start string, allocated *string) panoramaWorkloadTimelineRow {
		return panoramaWorkloadTimelineRow{kind: "subtask", panoramaMetricObjectRow: panoramaMetricObjectRow{
			recordID: id, parentRecordID: "parent", memberID: member, projectID: "project", estimateMinutes: &minutes,
			plannedStartDate: start, plannedDueDate: start, allocatedMinutes: allocated,
		}}
	}
	first, second, third := "0.333333333333", "0.666666666667", "2"
	unscheduled := item("a", "item-a-unscheduled", "", nil)
	unscheduled.estimateMinutes = nil
	unscheduled.workloadUnscheduled = true
	rows := []panoramaWorkloadTimelineRow{
		item("b", "item-b", "2026-12-07", &third),
		unscheduled,
		item("a", "item-a-incomplete", "", nil),
		item("a", "item-a-later", "2026-12-09", &second),
		item("a", "item-a-first", "2026-12-07", &first),
	}
	labels := map[string]string{"a": "A", "b": "B"}
	workTimes := map[string]planningbiz.MemberWorkTime{
		"a": {
			MemberID:        "a",
			WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{{Weekday: 1, Minutes: 360}, {Weekday: 3, Minutes: 420}},
			Absences:        []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-12-09", EndDate: "2026-12-09", Minutes: 0}},
		},
	}
	render := func(query panoramaquery.WorkloadTimelineInput, scope, state string) (panoramaquery.WorkloadTimelinePage, error) {
		t.Helper()
		return renderPanoramaWorkloadTimeline(t.Context(), query, panoramaquery.ReadRevision(string(revision)+state), sources, rows, labels, workTimes, calendar, scope)
	}
	page, err := render(input, "scope", "authorization")
	if err != nil || len(page.Items) != 1 || page.Items[0].RecordID != "item-a-first" || page.NextCursor == "" {
		t.Fatalf("bad first cursor page: %+v, %v", page, err)
	}
	wantAvail := []int{360, 0, 0}
	if len(page.Days) != 3 || page.Days[1].Working || len(page.Members) != 1 ||
		page.Members[0].Name != "A" || page.Members[0].ScheduledCount != 2 || page.Members[0].IncompleteCount != 1 ||
		page.Members[0].UnscheduledCount != 1 || page.Members[0].AllocatedMinutes == nil || *page.Members[0].AllocatedMinutes != "1" ||
		!slices.Equal(page.Members[0].AvailableMinutes, wantAvail) {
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
	assertPanoramaError(t, err, "invalid_cursor")
	_, err = render(input, "scope", "updated authorization")
	assertPanoramaError(t, err, "stale_query_cursor")

	labels["b"] = "Changed B"
	_, err = render(input, "scope", "authorization")
	assertPanoramaError(t, err, "stale_query_cursor")

	labels["b"] = "B"
	workTimes["hidden"] = planningbiz.MemberWorkTime{MemberID: "hidden", WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{{Weekday: 1, Minutes: 240}}}
	if _, err := render(input, "scope", "authorization"); err != nil {
		t.Fatalf("invisible member work time invalidated cursor: %v", err)
	}
	// Wednesday is fully covered by an absence, so its working minutes are invisible.
	workTimes["a"].WorkingWeekdays[1].Minutes = 180
	if _, err := render(input, "scope", "authorization"); err != nil {
		t.Fatalf("absence-capped weekday invalidated cursor: %v", err)
	}
	workTimes["a"].WorkingWeekdays[0].Minutes = 300
	_, err = render(input, "scope", "authorization")
	assertPanoramaError(t, err, "stale_query_cursor")

	clear(workTimes)
	input.Cursor = ""
	defaults, err := render(input, "scope", "authorization")
	if err != nil || defaults.NextCursor == "" {
		t.Fatalf("calendar-only page: %+v, %v", defaults, err)
	}
	input.Cursor = defaults.NextCursor
	workTimes["a"] = planningbiz.MemberWorkTime{MemberID: "a", WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{}, Revision: 1}
	if _, err := render(input, "scope", "authorization"); err != nil {
		t.Fatalf("saving an empty week changed the effective calendar: %v", err)
	}
}

func TestPanoramaWorkloadRevisionFollowsEffectiveSourcesAndPreferences(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	input := panoramaquery.WorkloadTimelineInput{Scope: "personal"}
	sources := []panoramaQuerySource{{source: viewSource{ProjectID: "project", TypeID: "task"}, configRevision: 4}}
	read := func(requested, effective panoramaquery.WorkloadTimelineInput) (string, panoramaquery.ReadRevision) {
		t.Helper()
		scope, revision, err := panoramaWorkloadTimelineFingerprints(subject, "view", sources, requested, effective)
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

func TestPanoramaSourceFilterUsesOnlyPublicFields(t *testing.T) {
	fields := []fieldDef{
		{ID: "public", Kind: "text"},
		{ID: "private", Kind: "text", ReadGroupIDs: []string{"reviewers"}},
	}
	filter := panoramaquery.RecordQueryFilter{FieldID: "public", Operator: "contains", Value: json.RawMessage("\"ready\"")}
	nodes, err := compileSourceFilter(filter, fields)
	if err != nil || len(nodes) != 1 || nodes[0].FieldID != "public" || nodes[0].ValueText != "ready" {
		t.Fatalf("public filter = %+v, %v", nodes, err)
	}
	filter.FieldID = "private"
	_, err = compileSourceFilter(filter, fields)
	assertPanoramaError(t, err, "invalid_record_filter")
}
