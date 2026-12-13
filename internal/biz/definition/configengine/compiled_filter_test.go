package configengine

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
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
