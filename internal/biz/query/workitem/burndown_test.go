package workitem

import (
	"strconv"
	"testing"
	"time"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestSprintDailyTrend(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour int) time.Time {
		return time.Date(2026, time.March, day, hour, 0, 0, 0, loc).UTC()
	}
	start, now := at(7, 18), at(13, 12)
	done, reopened := at(8, 0), at(10, 0)
	left, leftAgain, bLeft := at(9, 0), at(9, 10), at(11, 0)
	terminated, resumed := at(11, 12), at(12, 0)
	entries := []SprintScopeEntry{
		{Initial: true, AddedAt: start, Item: SprintReportItem{ID: "a", RemovedAt: &left}},
		{AddedAt: at(9, 7), Item: SprintReportItem{ID: "a", RemovedAt: &leftAgain}},
		{AddedAt: at(10, 9), Item: SprintReportItem{ID: "a", StatusCategory: "done"}},
		{AddedAt: at(8, 23), Item: SprintReportItem{ID: "b", RemovedAt: &bLeft}},
	}
	spans := map[string][]SprintStatusSpan{
		"a": {
			{EnteredAt: at(6, 3), ExitedAt: &done, Category: "todo"},
			{EnteredAt: done, ExitedAt: &reopened, Category: "done"},
			{EnteredAt: reopened, ExitedAt: &terminated, Category: "in_progress"},
			{EnteredAt: resumed, Category: "in_progress"},
		},
		"b": {{EnteredAt: start, Category: "done"}},
	}
	report := SprintReport{Sprint: SprintSummary{State: SprintStateActive, StartedAt: &start, DueDate: "2026-03-20"}}
	report.AddRecordedItems(entries)
	report.AddDailyTrend(loc, now, &now, entries, spans)
	if report.Committed.ItemCount != 1 || !report.HistoryComplete || report.TimeZone != loc.String() ||
		report.CurrentThrough == nil || !report.CurrentThrough.Equal(now) || len(report.DailyTrend) != 7 {
		t.Fatalf("trend = %+v, committed = %+v", report.SprintTrend, report.Committed)
	}
	for i, want := range []struct {
		date                                          string
		scope, done, terminated, left, added, removed int
	}{
		{"2026-03-07", 1, 0, 0, 1, 0, 0},
		{"2026-03-08", 2, 2, 0, 0, 1, 0},
		{"2026-03-09", 1, 1, 0, 0, 1, 2},
		{"2026-03-10", 2, 1, 0, 1, 1, 0},
		{"2026-03-11", 1, 0, 1, 0, 0, 1},
		{"2026-03-12", 1, 0, 0, 1, 0, 0},
		{"2026-03-13", 1, 1, 0, 0, 0, 0},
	} {
		got := report.DailyTrend[i]
		if got.Date != want.date || got.InScope != want.scope || got.Added != want.added || got.Removed != want.removed ||
			got.Done == nil || *got.Done != want.done || got.Terminated == nil || *got.Terminated != want.terminated ||
			got.Remaining == nil || *got.Remaining != want.left {
			t.Errorf("day %d = %+v, want %+v", i, got, want)
		}
	}
}

func TestSprintDailyTrendEarlyClose(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.October, 31, 23, 30, 0, 0, loc)
	late := time.Date(2026, time.November, 1, 23, 30, 0, 0, loc)
	closed := time.Date(2026, time.November, 2, 0, 0, 0, 0, loc)
	now := closed.AddDate(0, 0, 20)
	report := SprintReport{Sprint: SprintSummary{State: SprintStateCompleted, StartedAt: &start, CompletedAt: &closed, DueDate: "2026-11-20"}}
	done, terminated := "done", "terminated"
	entries := []SprintScopeEntry{
		{Initial: true, AddedAt: start, Item: SprintReportItem{ID: "a", StatusCategory: "todo"}, FinalCategory: &done},
		{AddedAt: late, Item: SprintReportItem{ID: "b", StatusCategory: "done"}, FinalCategory: &terminated},
	}
	spans := map[string][]SprintStatusSpan{
		"a": {{EnteredAt: start, Category: "todo"}},
		"b": {{EnteredAt: late, Category: "in_progress"}},
	}
	report.AddDailyTrend(loc, now, &now, entries, spans)
	if !report.HistoryComplete || report.CurrentThrough == nil || !report.CurrentThrough.Equal(closed) || len(report.DailyTrend) != 3 {
		t.Fatalf("closed trend = %+v", report.SprintTrend)
	}
	if afterDST := report.DailyTrend[1]; afterDST.Added != 1 || *afterDST.Remaining != 2 {
		t.Fatalf("25-hour day = %+v", afterDST)
	}
	final := report.DailyTrend[2]
	if final.Date != "2026-11-02" || final.InScope != 2 || *final.Done != 1 || *final.Terminated != 1 || *final.Remaining != 0 {
		t.Fatalf("frozen endpoint = %+v", final)
	}
	entries[1].FinalCategory = nil
	report.AddDailyTrend(loc, now, &now, entries, spans)
	if report.HistoryComplete || report.DailyTrend[2].Done != nil {
		t.Fatal("missing frozen category fell back to current status")
	}
}

func TestSprintDailyTrendReopenInScope(t *testing.T) {
	start := time.Date(2026, 5, 2, 9, 0, 0, 0, time.UTC)
	before := start.AddDate(0, 0, -1)
	reopened := start.AddDate(0, 0, 1)
	done := start.AddDate(0, 0, 2)
	now := start.AddDate(0, 0, 3)
	report := SprintReport{Sprint: SprintSummary{State: SprintStateActive, StartedAt: &start, DueDate: "2026-05-03"}}
	entries := []SprintScopeEntry{
		{AddedAt: before, Item: SprintReportItem{ID: "a", RemovedAt: &before}},
		{AddedAt: start, Initial: true, Item: SprintReportItem{ID: "b", StatusCategory: "done"}},
	}
	history := map[string][]SprintStatusSpan{"b": {
		{EnteredAt: before, ExitedAt: &reopened, Category: "done"},
		{EnteredAt: reopened, ExitedAt: &done, Category: "in_progress"},
		{EnteredAt: done, Category: "done"},
	}}
	report.AddDailyTrend(time.UTC, now, &now, entries, history)
	if !report.HistoryComplete || len(report.DailyTrend) != 4 {
		t.Fatalf("overdue sprint = %+v", report.SprintTrend)
	}
	for i, want := range []int{1, 0, 1, 1} {
		p := report.DailyTrend[i]
		if p.InScope != 1 || p.Added != 0 || p.Removed != 0 || *p.Done != want || *p.Remaining != 1-want {
			t.Errorf("reopened item on %s = %+v", p.Date, p)
		}
	}
}

func TestSprintDailyTrendCoverage(t *testing.T) {
	start := time.Date(2026, time.June, 1, 14, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, time.June, 2, 0, 0, 0, 0, time.UTC)
	now := start.AddDate(0, 0, 2)
	report := SprintReport{Sprint: SprintSummary{State: SprintStatePlanned}}
	report.AddDailyTrend(time.UTC, now, &now, nil, nil)
	if report.DailyTrend == nil || len(report.DailyTrend) != 0 || report.CurrentThrough != nil {
		t.Fatalf("planned trend = %+v", report.SprintTrend)
	}
	report.Sprint = SprintSummary{State: SprintStateActive, StartedAt: &start}
	entries := []SprintScopeEntry{{Initial: true, AddedAt: start, Item: SprintReportItem{ID: "a", StatusCategory: "terminated"}}}
	for _, tc := range []struct {
		name    string
		through *time.Time
		span    SprintStatusSpan
		known   [2]bool
	}{
		{"backfill", nil, SprintStatusSpan{EnteredAt: start, Category: "todo"}, [2]bool{}},
		{"pending at midnight", &midnight, SprintStatusSpan{EnteredAt: start, Category: "todo"}, [2]bool{true, false}},
		{"missing prefix", &now, SprintStatusSpan{EnteredAt: midnight, Category: "todo"}, [2]bool{false, true}},
		{"synthetic", &now, SprintStatusSpan{EnteredAt: start, Category: "todo", Synthetic: true}, [2]bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report.AddDailyTrend(time.UTC, now, tc.through, entries, map[string][]SprintStatusSpan{"a": {tc.span}})
			if report.HistoryComplete || len(report.DailyTrend) != 3 ||
				(report.CurrentThrough == nil) != (tc.through == nil) || tc.through != nil && !report.CurrentThrough.Equal(*tc.through) {
				t.Fatalf("coverage = %+v", report.SprintTrend)
			}
			for i, known := range tc.known {
				p := report.DailyTrend[i]
				if p.InScope != 1 || (p.Done != nil) != known || (p.Terminated != nil) != known || (p.Remaining != nil) != known ||
					known && (*p.Remaining != 1 || *p.Terminated != 0) {
					t.Errorf("day %d = %+v, known = %t", i, p, known)
				}
			}
			if today := report.DailyTrend[2]; today.Terminated == nil || *today.Terminated != 1 {
				t.Fatalf("live point = %+v", today)
			}
		})
	}
}

func TestSprintDailyTrendLimits(t *testing.T) {
	start := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	removed := start.AddDate(0, 0, 1)
	var entries []SprintScopeEntry
	spans := make(map[string][]SprintStatusSpan)
	for i := range workitemmodel.MaxSprintScopeItems {
		id := strconv.Itoa(i)
		entries = append(entries, SprintScopeEntry{AddedAt: start, Initial: true, Item: SprintReportItem{ID: id, RemovedAt: &removed}})
		spans[id] = []SprintStatusSpan{{EnteredAt: start, Category: "todo"}}
	}
	entries = append(entries, SprintScopeEntry{AddedAt: removed, Item: SprintReportItem{ID: "late", StatusCategory: "done"}})
	spans["late"] = []SprintStatusSpan{{EnteredAt: removed, Category: "done"}}
	report := SprintReport{Sprint: SprintSummary{State: SprintStateActive, StartedAt: &start}}
	report.AddRecordedItems(entries)
	for _, days := range []int{366, 3660} {
		now := start.AddDate(0, 0, days-1)
		report.AddDailyTrend(time.UTC, now, &now, entries, spans)
		if len(report.Items) != workitemmodel.MaxSprintScopeItems || len(report.DailyTrend) != days || !report.HistoryComplete ||
			report.DailyTrend[0].InScope != workitemmodel.MaxSprintScopeItems || report.DailyTrend[1].Removed != workitemmodel.MaxSprintScopeItems ||
			report.DailyTrend[1].Added != 1 || *report.DailyTrend[1].Done != 1 || *report.DailyTrend[days-1].Done != 1 ||
			report.DailyTrend[days-1].Date != now.Format(time.DateOnly) {
			t.Fatalf("incomplete trend for %d days and %d items", days, len(entries))
		}
	}
}
