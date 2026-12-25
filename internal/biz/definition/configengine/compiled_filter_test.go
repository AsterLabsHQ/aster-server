package configengine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestCompileRecordFilterASTAndModes(t *testing.T) {
	fields := map[string]RecordFilterField{
		"score":   {Kind: "number", Formula: true},
		"status":  {Kind: "select", Options: []string{"open", "done"}},
		"comment": {Kind: "text"},
	}
	rawFilter := &RecordQueryFilter{
		All: []RecordQueryFilter{
			{FieldID: "status", Operator: "eq", Value: json.RawMessage(`"open"`)},
			{Any: []RecordQueryFilter{
				{FieldID: "score", Operator: "gt", Value: json.RawMessage(`10`)},
				{FieldID: "comment", Operator: "contains", Value: json.RawMessage(`"urgent"`)},
			}},
		},
	}
	normalized, err := NormalizeRecordQueryFilter(rawFilter)
	if err != nil {
		t.Fatalf("normalize filter: %v", err)
	}

	// Native mode rejects formula field
	if _, err := CompileRecordFilter(*normalized, fields, RecordFilterNative); err == nil {
		t.Fatal("expected native mode to reject formula field")
	}

	// Candidate mode replaces formula leaf with "true"
	cand, err := CompileRecordFilter(*normalized, fields, RecordFilterCandidate)
	if err != nil {
		t.Fatalf("candidate compile: %v", err)
	}
	if len(cand) != 5 || cand[0].Op != "all" || cand[2].Op != "any" || cand[3].Op != "true" || cand[4].Op != "leaf" {
		t.Fatalf("unexpected candidate AST: %+v", cand)
	}

	// Computed mode keeps formula leaf marked Formula: true
	comp, err := CompileRecordFilter(*normalized, fields, RecordFilterComputed)
	if err != nil {
		t.Fatalf("computed compile: %v", err)
	}
	if len(comp) != 5 || !comp[3].Formula || comp[3].Op != "leaf" || comp[3].FieldID != "score" {
		t.Fatalf("unexpected computed AST: %+v", comp)
	}
}

func TestCompileRecordFilterOperandTagLimits(t *testing.T) {
	tags := make([]string, 51)
	for i := range tags {
		tags[i] = strconv.Itoa(i)
	}
	for _, test := range []struct {
		name string
		max  int
		size int
		ok   bool
	}{
		{"work_item_at_limit", 20, 20, true},
		{"work_item_over_limit", 20, 21, false},
		{"saved_view_at_limit", 0, 50, true},
		{"saved_view_over_limit", 0, 51, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(tags[:test.size])
			if err != nil {
				t.Fatal(err)
			}
			kind, value, text, err := CompileRecordFilterOperand(
				RecordQueryFilter{Operator: "eq", Value: raw},
				RecordFilterField{Kind: "tags", MaxTagValues: test.max},
			)
			if (err == nil) != test.ok {
				t.Fatalf("compiled %d tags with limit %d: %v", test.size, test.max, err)
			}
			if test.ok && (kind != "array" || string(value) != string(raw) || text != "") {
				t.Fatalf("unexpected operands: %q %s %q", kind, value, text)
			}
		})
	}
}

func TestCompileRecordFilterOperandSQLPayload(t *testing.T) {
	for _, test := range []struct {
		fieldKind, op, raw    string
		jsonKind, value, text string
	}{
		{"number", "gte", "2.5", "number", "2.5", ""},
		{"date", "lt", "\"2026-01-02\"", "string", "", "2026-01-02"},
		{"text", "contains", "\"test \\" + "u0026 input\"", "string", "", "test & input"},
		{"attachment", "is_set", "", "array", "", ""},
	} {
		t.Run(test.fieldKind+"/"+test.op, func(t *testing.T) {
			kind, value, text, err := CompileRecordFilterOperand(
				RecordQueryFilter{Operator: test.op, Value: json.RawMessage(test.raw)},
				RecordFilterField{Kind: test.fieldKind},
			)
			if err != nil || kind != test.jsonKind || string(value) != test.value || text != test.text {
				t.Fatalf("compile operands: got %q %q %q (%v)", kind, value, text, err)
			}
		})
	}
}

func TestNormalizeRecordQueryFilterAnchorPolicies(t *testing.T) {
	anchor := RecordQueryFilter{FieldID: "status", Operator: "eq", AnchorFieldID: "origin"}
	filter := &RecordQueryFilter{All: []RecordQueryFilter{anchor}}
	if _, err := NormalizeRecordQueryFilterForRead(filter); !errs.HasCode(err, "invalid_related_view_filter") {
		t.Fatalf("query anchor error = %v", err)
	}
	if _, err := NormalizeRecordQueryFilter(filter); !errs.HasCode(err, "invalid_record_filter") {
		t.Fatalf("configuration or link filter anchor error = %v", err)
	}
	normalized, err := NormalizeRecordQueryFilterWithAnchor(filter, true)
	if err != nil || normalized.All[0].AnchorFieldID != anchor.AnchorFieldID {
		t.Fatalf("valid related-view anchor = %+v, %v", normalized, err)
	}
}

func TestResolveRecordFilterRelativeDates(t *testing.T) {
	// A Sunday, so the week started six days earlier.
	today := time.Date(2028, 3, 5, 23, 30, 0, 0, time.FixedZone("east", 8*3600))
	fields := map[string]RecordFilterField{"due": {Kind: "date"}}
	for _, test := range []struct {
		operator string
		dates    RelativeDateRange
		want     string
	}{
		{"within", RelativeDateRange{Unit: "day", From: -6, To: 0}, `{"startDate":"2028-02-28","endDate":"2028-03-05"}`},
		{"within", RelativeDateRange{Unit: "week"}, `{"startDate":"2028-02-28","endDate":"2028-03-05"}`},
		{"within", RelativeDateRange{Unit: "week", From: 1, To: 2}, `{"startDate":"2028-03-06","endDate":"2028-03-19"}`},
		{"within", RelativeDateRange{Unit: "month", From: -1, To: -1}, `{"startDate":"2028-02-01","endDate":"2028-02-29"}`},
		{"within", RelativeDateRange{Unit: "month", From: -3, To: 10}, `{"startDate":"2027-12-01","endDate":"2029-01-31"}`},
		{"lt", RelativeDateRange{Unit: "month"}, `"2028-03-01"`},
		{"gte", RelativeDateRange{Unit: "month"}, `"2028-03-01"`},
		{"lte", RelativeDateRange{Unit: "month"}, `"2028-03-31"`},
		{"gt", RelativeDateRange{Unit: "month"}, `"2028-03-31"`},
	} {
		filter := &RecordQueryFilter{All: []RecordQueryFilter{{FieldID: "due", Operator: test.operator, RelativeDate: &test.dates}}}
		normalized, err := NormalizeRecordQueryFilter(filter)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CompileRecordFilter(*normalized, fields, RecordFilterNative); !errs.HasCode(err, "invalid_record_filter") {
			t.Fatalf("unresolved filter compiled: %v", err)
		}
		resolved, err := ResolveRecordFilter(normalized, fields, "", today)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(resolved.All[0].Value); got != test.want || resolved.All[0].RelativeDate != nil {
			t.Errorf("%s %+v = %s, want %s", test.operator, test.dates, got, test.want)
		}
		if _, err := CompileRecordFilter(*resolved, fields, RecordFilterNative); err != nil {
			t.Errorf("%s %+v: %v", test.operator, test.dates, err)
		}
		if normalized.All[0].RelativeDate == nil || normalized.All[0].Value != nil {
			t.Fatal("resolving changed the saved filter")
		}
	}
}

func TestResolveRecordFilterCurrentMember(t *testing.T) {
	fields := map[string]RecordFilterField{"owner": {Kind: "member"}, "labels": {Kind: "tags"}}
	for value, want := range map[string]string{"": `["zhou"]`, `["chen"]`: `["chen","zhou"]`, `["zhou"]`: `["zhou"]`} {
		filter := &RecordQueryFilter{FieldID: "owner", Operator: "any_of", IncludeCurrentMember: true}
		if value != "" {
			filter.Value = json.RawMessage(value)
		}
		resolved, err := ResolveRecordFilter(filter, fields, "zhou", time.Now())
		if err != nil || string(resolved.Value) != want || RecordFilterIsDynamic(resolved) {
			t.Fatalf("current member with %q = %+v, %v", value, resolved, err)
		}
	}
	filter := RecordQueryFilter{FieldID: "owner", Operator: "any_of", IncludeCurrentMember: true}
	if _, err := ResolveRecordFilter(&filter, fields, "", time.Now()); !errs.HasCode(err, "invalid_record_filter") {
		t.Fatalf("caller without a member: %v", err)
	}
	if err := ValidateRecordFilter(filter, fields); err != nil {
		t.Fatal(err)
	}
	filter.FieldID = "labels"
	if err := ValidateRecordFilter(filter, fields); !errs.HasCode(err, "invalid_record_filter") {
		t.Fatalf("current member on a tag field: %v", err)
	}
}

func TestRecordFilterListAndRangeOperators(t *testing.T) {
	week := &RelativeDateRange{Unit: "week"}
	fields := map[string]RecordFilterField{
		"text": {Kind: "text"}, "date": {Kind: "date"}, "date_range": {Kind: "date_range"}, "member": {Kind: "member"}, "tags": {Kind: "tags"}, "number": {Kind: "number"},
		"select": {Kind: "select", Options: []string{"low", "high"}}, "multi_select": {Kind: "multi_select", Options: []string{"low", "high"}},
	}
	for _, test := range []struct {
		filter RecordQueryFilter
		valid  bool
	}{
		{RecordQueryFilter{FieldID: "select", Operator: "any_of", Value: json.RawMessage(`["low","high"]`)}, true},
		{RecordQueryFilter{FieldID: "select", Operator: "none_of", Value: json.RawMessage(`["low"]`)}, true},
		{RecordQueryFilter{FieldID: "select", Operator: "any_of", Value: json.RawMessage(`["gone"]`)}, false},
		{RecordQueryFilter{FieldID: "select", Operator: "any_of", Value: json.RawMessage(`[]`)}, false},
		{RecordQueryFilter{FieldID: "select", Operator: "any_of", Value: json.RawMessage(`"low"`)}, false},
		{RecordQueryFilter{FieldID: "select", Operator: "any_of"}, false},
		{RecordQueryFilter{FieldID: "select", Operator: "all_of", Value: json.RawMessage(`["low"]`)}, false},
		{RecordQueryFilter{FieldID: "multi_select", Operator: "all_of", Value: json.RawMessage(`["low","high"]`)}, true},
		{RecordQueryFilter{FieldID: "tags", Operator: "none_of", Value: json.RawMessage(`["beta"]`)}, true},
		{RecordQueryFilter{FieldID: "text", Operator: "any_of", Value: json.RawMessage(`["a"]`)}, false},
		{RecordQueryFilter{FieldID: "text", Operator: "not_contains", Value: json.RawMessage(`"a"`)}, true},
		{RecordQueryFilter{FieldID: "tags", Operator: "not_contains", Value: json.RawMessage(`"beta"`)}, true},
		{RecordQueryFilter{FieldID: "date", Operator: "not_contains", Value: json.RawMessage(`"2028"`)}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "within", Value: json.RawMessage(`{"startDate":"2028-01-01","endDate":"2028-01-31"}`)}, true},
		{RecordQueryFilter{FieldID: "date", Operator: "within", Value: json.RawMessage(`{"startDate":"2028-02-01","endDate":"2028-01-31"}`)}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "within", RelativeDate: week}, true},
		{RecordQueryFilter{FieldID: "date_range", Operator: "within", RelativeDate: week}, true},
		{RecordQueryFilter{FieldID: "date_range", Operator: "lt", RelativeDate: week}, false},
		{RecordQueryFilter{FieldID: "text", Operator: "within", RelativeDate: week}, false},
		{RecordQueryFilter{FieldID: "number", Operator: "gt", RelativeDate: week}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "eq", RelativeDate: week}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "gt", Value: json.RawMessage(`"2028-01-01"`), RelativeDate: week}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "within", RelativeDate: &RelativeDateRange{Unit: "year"}}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "within", RelativeDate: &RelativeDateRange{Unit: "day", From: 1}}, false},
		{RecordQueryFilter{FieldID: "date", Operator: "within", RelativeDate: &RelativeDateRange{Unit: "day", To: 1000}}, false},
		{RecordQueryFilter{FieldID: "member", Operator: "eq", IncludeCurrentMember: true}, false},
		{RecordQueryFilter{All: []RecordQueryFilter{{FieldID: "date", Operator: "is_set"}}, RelativeDate: week}, false},
	} {
		normalized, err := NormalizeRecordQueryFilter(&test.filter)
		if err == nil {
			err = ValidateRecordFilter(*normalized, fields)
		}
		if (err == nil) != test.valid || (err != nil && !errs.HasCode(err, "invalid_record_filter")) {
			raw, _ := json.Marshal(test.filter)
			t.Errorf("%s: valid = %v, want %v (%v)", raw, err == nil, test.valid, err)
		}
		if test.filter.Operator != "eq" && test.filter.Operator != "gt" && test.filter.All == nil {
			if _, err := NormalizeBasicRecordQueryFilter(&test.filter); !errs.HasCode(err, "invalid_record_filter") {
				t.Errorf("detail filter accepted %s: %v", test.filter.Operator, err)
			}
		}
	}
}

func TestRecordFilterNodeLimit(t *testing.T) {
	filter := RecordQueryFilter{All: make([]RecordQueryFilter, viewsmodel.MaxRecordFilterNodes-1)}
	for i := range filter.All {
		filter.All[i] = RecordQueryFilter{Property: "title", Operator: "is_set"}
	}
	if _, err := NormalizeRecordQueryFilter(&filter); err != nil {
		t.Fatalf("a filter with %d nodes returned %v", viewsmodel.MaxRecordFilterNodes, err)
	}
	filter.All[0] = RecordQueryFilter{Any: []RecordQueryFilter{filter.All[1]}}
	if _, err := NormalizeRecordQueryFilter(&filter); !errs.HasCode(err, "invalid_record_filter") {
		t.Fatalf("a larger filter returned %v", err)
	}
}

func TestCompileRecordFilterProperties(t *testing.T) {
	fields := map[string]RecordFilterField{"span": {Kind: "date_range"}, "sum": {Kind: "date", Formula: true}}
	filter, err := NormalizeRecordQueryFilter(&RecordQueryFilter{All: []RecordQueryFilter{
		{Property: "status", Operator: "any_of", Value: json.RawMessage(`["gone"]`)},
		{Property: "created_at", Operator: "within", RelativeDate: &RelativeDateRange{Unit: "day"}},
		{FieldID: "span", Part: "end", Operator: "lt", Value: json.RawMessage(`"2028-03-05"`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if ids := CollectRecordFilterFields(*filter, nil); len(ids) != 1 || ids[0] != "span" || !RecordFilterNeedsZone(filter) {
		t.Fatalf("the filter uses the fields %v", ids)
	}
	today := time.Date(2028, 3, 5, 0, 0, 0, 0, time.UTC)
	resolved, err := ResolveRecordFilter(filter, fields, "", today)
	if err != nil {
		t.Fatal(err)
	}
	// Only the queries that evaluate properties allow them.
	if _, err := CompileRecordFilter(*resolved, fields, RecordFilterNative); !errs.HasCode(err, "invalid_record_filter") {
		t.Fatalf("a query without properties returned %v", err)
	}
	AllowRecordFilterProperties(fields, "Asia/Shanghai")
	nodes, err := CompileRecordFilter(*resolved, fields, RecordFilterNative)
	if err != nil {
		t.Fatal(err)
	}
	if status := nodes[1]; status.FieldID != "record.status" || status.Part != "property" || status.FieldKind != "select" || string(status.Value) != `["gone"]` {
		t.Errorf("unexpected status node: %+v", status)
	}
	if created := nodes[2]; created.FieldID != "record.created_at" || created.Zone != "Asia/Shanghai" || string(created.Value) != `{"startDate":"2028-03-05","endDate":"2028-03-05"}` {
		t.Errorf("unexpected creation node: %+v", created)
	}
	if end := nodes[3]; end.FieldID != "span" || end.Part != "end" || end.FieldKind != "date" || end.ValueText != "2028-03-05" {
		t.Errorf("unexpected range node: %+v", end)
	}
	basic := RecordQueryFilter{Property: "title", Operator: "is_set"}
	if _, err := NormalizeBasicRecordQueryFilter(&basic); !errs.HasCode(err, "invalid_record_filter") {
		t.Errorf("a basic filter accepted a property: %v", err)
	}

	types := &RecordQueryFilter{Any: []RecordQueryFilter{
		{Property: "type", Operator: "eq", Value: json.RawMessage(`"bug"`)},
		{Property: "type", Operator: "none_of", Value: json.RawMessage(`["bug","task"]`)},
		{Property: "status", Operator: "eq", Value: json.RawMessage(`"bug"`)},
	}}
	copied := CloneRecordFilter(types, nil)
	rewriteRecordFilterTypes(copied, func(id string) string { return "new-" + id })
	if string(copied.Any[0].Value) != `"new-bug"` || string(copied.Any[1].Value) != `["new-bug","new-task"]` || string(copied.Any[2].Value) != `"bug"` ||
		string(types.Any[0].Value) != `"bug"` {
		t.Errorf("unexpected rewritten types: %+v from %+v", copied, types)
	}
	for operator, want := range map[string]bool{"none_of": true, "is_empty": false} {
		if got := templateViewFilterUsesMember(RecordQueryFilter{Property: "assignee", Operator: operator, Value: json.RawMessage(`["zhou"]`)}, nil); got != want {
			t.Errorf("%s names a member: %t", operator, got)
		}
	}
}

func TestCompileRecordFilterStateProperty(t *testing.T) {
	fields := map[string]RecordFilterField{}
	AllowRecordFilterProperties(fields, "UTC")

	for _, op := range []string{"any_of", "none_of"} {
		filter, err := NormalizeRecordQueryFilter(&RecordQueryFilter{
			Property: "state",
			Operator: op,
			Value:    json.RawMessage(`["open","frozen","terminated"]`),
		})
		if err != nil {
			t.Fatalf("state %s normalize failed: %v", op, err)
		}
		nodes, err := CompileRecordFilter(*filter, fields, RecordFilterNative)
		if err != nil {
			t.Fatalf("state %s compile failed: %v", op, err)
		}
		if len(nodes) != 1 || nodes[0].FieldID != "record.state" || nodes[0].Part != "property" || nodes[0].Operator != op {
			t.Fatalf("unexpected compiled state node: %+v", nodes)
		}
	}

	// Operators other than any_of/none_of are rejected.
	for _, op := range []string{"eq", "ne", "all_of"} {
		raw := json.RawMessage(`"open"`)
		if op == "all_of" {
			raw = json.RawMessage(`["open"]`)
		}
		if _, err := NormalizeRecordQueryFilter(&RecordQueryFilter{Property: "state", Operator: op, Value: raw}); !errs.HasCode(err, "invalid_record_filter") {
			t.Fatalf("state operator %s expected invalid_record_filter, got %v", op, err)
		}
	}

	// Unknown state value or empty list is rejected at compile time.
	for _, raw := range []string{`["archived"]`, `[]`} {
		filter, err := NormalizeRecordQueryFilter(&RecordQueryFilter{
			Property: "state",
			Operator: "any_of",
			Value:    json.RawMessage(raw),
		})
		if err != nil {
			t.Fatalf("normalize %s: %v", raw, err)
		}
		if _, err := CompileRecordFilter(*filter, fields, RecordFilterNative); !errs.HasCode(err, "invalid_record_filter") {
			t.Fatalf("state value %s expected invalid_record_filter, got %v", raw, err)
		}
	}
}

func TestCompileRecordFilterSprintProperty(t *testing.T) {
	fields := map[string]RecordFilterField{}
	AllowRecordFilterProperties(fields, "UTC")
	sprintField := fields["record.sprint"]
	sprintField.SprintSourceRelationIDs = []string{"iteration_requirement"}
	sprintField.SprintTargetRelationIDs = []string{"bug_iteration"}
	fields["record.sprint"] = sprintField

	const sprintID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
	for _, op := range []string{"any_of", "none_of"} {
		filter, err := NormalizeRecordQueryFilter(&RecordQueryFilter{
			Property: "sprint",
			Operator: op,
			Value:    json.RawMessage(`["active","` + sprintID + `"]`),
		})
		if err != nil {
			t.Fatalf("sprint %s normalize failed: %v", op, err)
		}
		if !RecordFilterUsesSprint(filter) {
			t.Fatalf("RecordFilterUsesSprint returned false for %+v", filter)
		}
		if err := ValidateRecordFilter(*filter, fields); err != nil {
			t.Fatalf("sprint %s saved view validation failed: %v", op, err)
		}
		nodes, err := CompileRecordFilter(*filter, fields, RecordFilterNative)
		if err != nil {
			t.Fatalf("sprint %s compile failed: %v", op, err)
		}
		if len(nodes) != 1 || nodes[0].FieldID != "record.sprint" || nodes[0].Part != "property" ||
			nodes[0].Operator != op || nodes[0].ValueText != `{"src":["iteration_requirement"],"tgt":["bug_iteration"]}` {
			t.Fatalf("unexpected compiled sprint node: %+v", nodes)
		}
	}

	for _, op := range []string{"is_empty", "is_set"} {
		filter, err := NormalizeRecordQueryFilter(&RecordQueryFilter{
			Property: "sprint",
			Operator: op,
		})
		if err != nil {
			t.Fatalf("sprint %s normalize failed: %v", op, err)
		}
		if err := ValidateRecordFilter(*filter, fields); err != nil {
			t.Fatalf("sprint %s validate failed: %v", op, err)
		}
		nodes, err := CompileRecordFilter(*filter, fields, RecordFilterNative)
		if err != nil {
			t.Fatalf("sprint %s compile failed: %v", op, err)
		}
		if len(nodes) != 1 || nodes[0].FieldID != "record.sprint" || nodes[0].Operator != op || len(nodes[0].Value) != 0 {
			t.Fatalf("unexpected compiled sprint presence node: %+v", nodes)
		}
	}

	// Sentinel compiles cleanly when no sprints match at runtime.
	sentinelNode, err := CompileRecordFilter(RecordQueryFilter{
		Property: "sprint",
		Operator: "any_of",
		Value:    json.RawMessage(`["` + EmptySprintFilterSentinel + `"]`),
	}, fields, RecordFilterNative)
	if err != nil || len(sentinelNode) != 1 {
		t.Fatalf("sentinel compile failed: %v %+v", err, sentinelNode)
	}

	// Unsupported operators, invalid values, and includeCurrentMember are rejected.
	for _, invalidFilter := range []RecordQueryFilter{
		{Property: "sprint", Operator: "eq", Value: json.RawMessage(`"` + sprintID + `"`)},
		{Property: "sprint", Operator: "all_of", Value: json.RawMessage(`["` + sprintID + `"]`)},
		{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`[]`)},
		{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["not-a-sprint-id"]`)},
		{Property: "sprint", Operator: "any_of", IncludeCurrentMember: true},
		{Property: "sprint", Operator: "is_empty", Value: json.RawMessage(`["active"]`)},
	} {
		if _, err := NormalizeRecordQueryFilter(&invalidFilter); !errs.HasCode(err, "invalid_record_filter") {
			t.Fatalf("expected invalid_record_filter for %+v, got %v", invalidFilter, err)
		}
	}
}

func TestCompileRecordFilterCascadingOptionExpansion(t *testing.T) {
	optionParents := map[string]string{
		"child":      "root",
		"grandchild": "child",
		"other":      "",
	}
	fields := map[string]RecordFilterField{
		"cat": {
			Kind:          "select",
			Options:       []string{"root", "child", "grandchild", "other"},
			OptionParents: optionParents,
		},
		"cats": {
			Kind:          "multi_select",
			Options:       []string{"root", "child", "grandchild", "other"},
			OptionParents: optionParents,
		},
	}

	// eq and ne on a parent expand once at compile time to include children and grandchildren.
	for _, op := range []string{"eq", "ne"} {
		nodes, err := CompileRecordFilter(RecordQueryFilter{
			FieldID: "cat", Operator: op, Value: json.RawMessage(`"root"`),
		}, fields, RecordFilterNative)
		if err != nil {
			t.Fatalf("compile select %s parent: %v", op, err)
		}
		var expanded []string
		if len(nodes) != 1 || nodes[0].JSONKind != "string" || json.Unmarshal(nodes[0].Value, &expanded) != nil ||
			!slices.Equal(expanded, []string{"root", "child", "grandchild"}) {
			t.Fatalf("select %s parent compiled = %+v", op, nodes)
		}
	}

	// Leaf eq stays a scalar string payload.
	leafNodes, err := CompileRecordFilter(RecordQueryFilter{
		FieldID: "cat", Operator: "eq", Value: json.RawMessage(`"grandchild"`),
	}, fields, RecordFilterNative)
	if err != nil || len(leafNodes) != 1 || leafNodes[0].JSONKind != "string" || string(leafNodes[0].Value) != `"grandchild"` {
		t.Fatalf("select eq leaf compiled = %+v, %v", leafNodes, err)
	}

	// any_of and none_of expand on both select and multi_select.
	for _, tc := range []struct {
		fieldID  string
		wantKind string
	}{
		{"cat", "string"},
		{"cats", "array"},
	} {
		for _, op := range []string{"any_of", "none_of"} {
			nodes, err := CompileRecordFilter(RecordQueryFilter{
				FieldID: tc.fieldID, Operator: op, Value: json.RawMessage(`["root"]`),
			}, fields, RecordFilterNative)
			if err != nil {
				t.Fatalf("compile %s %s parent: %v", tc.fieldID, op, err)
			}
			var expanded []string
			if len(nodes) != 1 || nodes[0].JSONKind != tc.wantKind || json.Unmarshal(nodes[0].Value, &expanded) != nil ||
				!slices.Equal(expanded, []string{"root", "child", "grandchild"}) {
				t.Fatalf("%s %s parent compiled = %+v", tc.fieldID, op, nodes)
			}
		}
	}

	// Caller list limit stays 100, while the expanded descendant list may exceed 100.
	largeOptions := make([]string, 0, 121)
	largeParents := make(map[string]string, 121)
	largeOptions = append(largeOptions, "root")
	for i := range 120 {
		id := fmt.Sprintf("leaf_%03d", i)
		largeOptions = append(largeOptions, id)
		largeParents[id] = "root"
	}
	largeField := RecordFilterField{Kind: "select", Options: largeOptions, OptionParents: largeParents}
	jsonKind, expandedRaw, _, err := CompileRecordFilterOperand(RecordQueryFilter{
		Operator: "any_of", Value: json.RawMessage(`["root"]`),
	}, largeField)
	if err != nil {
		t.Fatalf("expanded list >100 should succeed: %v", err)
	}
	var expandedLarge []string
	if jsonKind != "string" || json.Unmarshal(expandedRaw, &expandedLarge) != nil || len(expandedLarge) != 121 {
		t.Fatalf("expected 121 expanded values, got kind=%q len=%d", jsonKind, len(expandedLarge))
	}
	overLimit := make([]string, 101)
	for i := range overLimit {
		overLimit[i] = fmt.Sprintf("leaf_%03d", i)
	}
	overRaw, _ := json.Marshal(overLimit)
	if _, _, _, err := CompileRecordFilterOperand(RecordQueryFilter{
		Operator: "any_of", Value: overRaw,
	}, largeField); !errs.HasCode(err, "invalid_record_filter") {
		t.Fatalf("caller sending 101 values should still be rejected, got %v", err)
	}
}
