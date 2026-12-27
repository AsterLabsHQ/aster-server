package workitem

import (
	"slices"
	"strconv"
	"testing"

	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

func TestRecordGroupSwimlane(t *testing.T) {
	status := RecordGroupBy{Property: "status"}
	assignee := RecordGroupBy{Property: "assignee"}
	priority := RecordGroupBy{FieldID: "priority"}
	for _, test := range []struct {
		column RecordGroupBy
		lane   *RecordGroupBy
		valid  bool
	}{
		{priority, nil, true},
		{status, &assignee, true},
		{status, &priority, true},
		{priority, &assignee, false},
		{assignee, &priority, false},
		{status, &status, false},
		{status, &RecordGroupBy{}, false},
		{status, &RecordGroupBy{Property: "type"}, false},
		{status, &RecordGroupBy{Property: "assignee", FieldID: "priority"}, false},
		{status, &RecordGroupBy{FieldID: "bad id"}, false},
	} {
		input := RecordGroupInput{GroupBy: test.column, SwimlaneBy: test.lane}
		if input.ValidSwimlane() != test.valid {
			t.Errorf("column %+v, lane %+v: want valid=%v", test.column, test.lane, test.valid)
		}
	}
}

func TestRecordGroupWindows(t *testing.T) {
	lane, empty := "member-1", ""
	fields := make([]string, MaxRecordQueryFields+1)
	for i := range fields {
		fields[i] = "f" + strconv.Itoa(i)
	}
	windows := make([]RecordGroupWindow, MaxGroupWindows+1)
	for i := range windows {
		windows[i] = RecordGroupWindow{StatusID: "s" + strconv.Itoa(i), Limit: 1}
	}
	full := []RecordGroupWindow{
		{StatusID: "open", Offset: 1_000_000, Limit: 50},
		{StatusID: "open", LaneKey: &lane, Limit: 50},
		{StatusID: "review", LaneKey: &lane, Limit: 50},
		{StatusID: "done", Limit: 50},
	}
	for _, tc := range []struct {
		name   string
		change func(*RecordGroupInput)
		valid  bool
	}{
		{"full", func(*RecordGroupInput) {}, true},
		{"counts", func(in *RecordGroupInput) { in.Windows = nil }, true},
		{"columns", func(in *RecordGroupInput) { in.SwimlaneBy = nil; in.Windows = windows[:25] }, true},
		{"empty projection", func(in *RecordGroupInput) { in.FieldIDs = &[]string{} }, true},
		{"max fields", func(in *RecordGroupInput) { ids := fields[:84]; in.FieldIDs = &ids }, true},
		{"fields without windows", func(in *RecordGroupInput) { in.Windows = nil; in.FieldIDs = &[]string{} }, false},
		{"invalid field", func(in *RecordGroupInput) { in.FieldIDs = &[]string{"bad id"} }, false},
		{"too many fields", func(in *RecordGroupInput) { in.FieldIDs = &fields }, false},
		{"search", func(in *RecordGroupInput) { in.Search = "a" }, false},
		{"other group", func(in *RecordGroupInput) { in.GroupBy.Property = "type" }, false},
		{"lane without axis", func(in *RecordGroupInput) { in.SwimlaneBy = nil }, false},
		{"empty lane", func(in *RecordGroupInput) { in.Windows[1].LaneKey = &empty }, false},
		{"duplicate lane", func(in *RecordGroupInput) { in.Windows[2].StatusID = "open" }, false},
		{"duplicate at other offset", func(in *RecordGroupInput) { in.Windows[3].StatusID = "open" }, false},
		{"missing status", func(in *RecordGroupInput) { in.Windows[0].StatusID = "" }, false},
		{"empty list", func(in *RecordGroupInput) { in.Windows = []RecordGroupWindow{} }, false},
		{"too many windows", func(in *RecordGroupInput) { in.Windows = windows }, false},
		{"too many cards", func(in *RecordGroupInput) { in.Windows = append(in.Windows, windows[0]) }, false},
		{"negative offset", func(in *RecordGroupInput) { in.Windows[0].Offset = -1 }, false},
		{"large offset", func(in *RecordGroupInput) { in.Windows[0].Offset++ }, false},
		{"zero limit", func(in *RecordGroupInput) { in.Windows[0].Limit = 0 }, false},
		{"large limit", func(in *RecordGroupInput) { in.Windows[0].Limit++ }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := RecordGroupInput{GroupBy: RecordGroupBy{Property: "status"}, SwimlaneBy: &RecordGroupBy{Property: "assignee"}, Windows: slices.Clone(full)}
			tc.change(&in)
			if in.ValidWindows() != tc.valid {
				t.Errorf("ValidWindows() should be %t", tc.valid)
			}
		})
	}
}

func TestRecordColumnLimits(t *testing.T) {
	open, review, first, second := "open", "review", "a", "b"
	result := RecordGroupResult{
		Total:     3,
		Groups:    []RecordGroup{{Key: &open, Count: 1}, {Key: &review, Count: 2}},
		Swimlanes: []RecordGroup{{Key: &first, Count: 3}, {Key: &second, Count: 1}},
		Cells: []RecordGroupCell{
			{StatusID: open, LaneKey: &first, Count: 1},
			{StatusID: open, LaneKey: &second, Count: 1},
			{StatusID: review, LaneKey: &first, Count: 2},
		},
	}
	limits := []viewsquery.BoardColumnLimit{{StatusID: open, Limit: 1}, {StatusID: review, Limit: 1}, {StatusID: "done", Limit: 2}}
	result.ApplyColumnLimits(limits)
	result.TrimGroups(1)
	want := []RecordColumnLimit{
		{StatusID: open, Limit: 1, Count: 1},
		{StatusID: review, Limit: 1, Count: 2, OverLimit: true},
		{StatusID: "done", Limit: 2},
	}
	if !result.HasMore || result.Total != 3 || !slices.Equal(result.ColumnLimits, want) {
		t.Fatalf("warnings depend on duplicated or truncated cells: %+v", result)
	}
	var empty RecordGroupResult
	empty.ApplyColumnLimits(limits)
	if len(empty.ColumnLimits) != len(limits) || empty.ColumnLimits[0].Count != 0 || empty.ColumnLimits[0].OverLimit {
		t.Fatalf("empty result: %+v", empty)
	}
}

func TestTrimRecordGroups(t *testing.T) {
	for _, test := range []struct{ columns, lanes, cells int }{
		{1000, 1000, 1000}, {1001, 0, 0}, {1, 1001, 1000}, {100, 101, 1001},
	} {
		result := RecordGroupResult{
			Groups:    make([]RecordGroup, test.columns),
			Swimlanes: make([]RecordGroup, test.lanes),
			Cells:     make([]RecordGroupCell, test.cells),
		}
		result.TrimGroups(MaxRecordGroups)
		more := max(test.columns, test.lanes, test.cells) > 1000
		if result.HasMore != more || len(result.Groups) != min(test.columns, 1000) ||
			len(result.Swimlanes) != min(test.lanes, 1000) || len(result.Cells) != min(test.cells, 1000) {
			t.Fatalf("unexpected truncation for %+v", test)
		}
	}
}
