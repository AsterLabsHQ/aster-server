package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestRecordFormulaFilterPredicateModes(t *testing.T) {
	filter := &RecordQueryFilter{All: []RecordQueryFilter{
		{FieldID: "computed-empty", Operator: "is_empty"},
		{Any: []RecordQueryFilter{
			{FieldID: "computed-number", Operator: "gt", Value: json.RawMessage(`9007199254740991.00001`)},
			{FieldID: "native", Operator: "eq", Value: json.RawMessage(`false`)},
		}},
	}}
	fields := map[string]configengine.RecordFilterField{
		"computed-empty": {Kind: "text", Formula: true}, "computed-number": {Kind: "number", Formula: true}, "native": {Kind: "boolean"},
	}
	query := newRecordQueryStatement(recordAccess{})
	baseArgs := len(query.args)
	candidate, err := recordQueryFilterPredicate(filter, fields, query, recordFilterCandidate)
	if err != nil || !strings.Contains(candidate, "true AND (true OR ") || strings.Contains(candidate, "computed.values") ||
		!slices.Equal(query.args[baseArgs:], []any{"native", "false"}) {
		t.Fatalf("candidate = %s, args %v, err %v", candidate, query.args, err)
	}
	query = newRecordQueryStatement(recordAccess{})
	computed, err := recordQueryFilterPredicate(filter, fields, query, recordFilterComputed)
	if err != nil || strings.Count(computed, "computed.values ? ") != 2 || !strings.Contains(computed, "'null'::jsonb") ||
		!strings.Contains(computed, "FROM field_defs filter_field") ||
		!slices.Equal(query.args[baseArgs:], []any{"computed-empty", "computed-number", "9007199254740991.00001", "native", "false"}) {
		t.Fatalf("computed = %s, args %v, err %v", computed, query.args, err)
	}
	invalid := &RecordQueryFilter{FieldID: "computed-number", Operator: "gt", Value: json.RawMessage(`"2"`)}
	if _, err := recordQueryFilterPredicate(invalid, fields, query, recordFilterCandidate); formulaTestErrCode(err) != "invalid_record_filter" {
		t.Fatalf("candidate accepted invalid formula operand: %v", err)
	}
	if _, err := recordQueryFilterPredicate(filter, fields, query, recordFilterNative); formulaTestErrCode(err) != "invalid_record_filter" {
		t.Fatalf("native predicate accepted formula input: %v", err)
	}
}

func TestRecordQueryFormulaOperandsPreserveAuthorizedEmpty(t *testing.T) {
	literal, ref, op := formulaTestLiteral, formulaTestRef, formulaTestOp
	fields := map[string][]Field{"item": {
		{ID: "base", Kind: "number"}, {ID: "private", Kind: "number"},
		formulaTestField("dependent", "number", op("add", ref("base"), literal("number", `0.00001`))),
		formulaTestField("exact", "number", op("add", ref("dependent"), literal("number", `0.00001`))),
		formulaTestField("empty", "number", op("divide", literal("number", `1`), literal("number", `0`))),
		formulaTestField("hidden", "number", op("coalesce", ref("private"), literal("number", `1`))),
		formulaTestField("text", "text", literal("text", `""`)),
		formulaTestField("flag", "boolean", literal("boolean", `false`)),
		formulaTestField("date", "date", literal("date", `"2026-01-01"`)),
	}}
	values := map[string]json.RawMessage{"base": json.RawMessage(`9007199254740991`), "private": json.RawMessage(`5`)}
	rows := []recordQueryRow{
		{RecordQueryItem: RecordQueryItem{ID: "work-1", TypeID: "item", Values: values},
			formulaReadable: []string{"base", "dependent", "exact", "empty", "hidden", "text", "flag", "date"}},
		{RecordQueryItem: RecordQueryItem{ID: "work-2", TypeID: "item", Values: values}},
	}
	requested := []string{"exact", "empty", "hidden", "text", "flag", "date"}
	if err := (recordAccess{}).projectRecordQueryFormulaOperands(t.Context(), rows, fields, &requested); err != nil {
		t.Fatal(err)
	}
	want := map[string]json.RawMessage{"exact": json.RawMessage(`9007199254740991.00002`), "empty": json.RawMessage(`null`),
		"text": json.RawMessage(`""`), "flag": json.RawMessage(`false`), "date": json.RawMessage(`"2026-01-01"`)}
	if !reflect.DeepEqual(rows[0].Values, want) || rows[1].Values == nil || len(rows[1].Values) != 0 || len(values) != 2 {
		t.Fatalf("operands = %s, %s, source %s; want %s and empty map", rows[0].Values, rows[1].Values, values, want)
	}
}
