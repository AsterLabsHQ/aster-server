package workitem

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func TestRecordFormulaFilterPredicateModes(t *testing.T) {
	filter := &workitemquery.RecordQueryFilter{All: []workitemquery.RecordQueryFilter{
		{FieldID: "computed-empty", Operator: "is_empty"},
		{Any: []workitemquery.RecordQueryFilter{
			{FieldID: "computed-number", Operator: "gt", Value: json.RawMessage(`9007199254740991.00001`)},
			{FieldID: "native", Operator: "eq", Value: json.RawMessage(`false`)},
		}},
	}}
	fields := map[string]configengine.RecordFilterField{
		"computed-empty": {Kind: "text", Formula: true}, "computed-number": {Kind: "number", Formula: true}, "native": {Kind: "boolean"},
	}
	nodes, err := configengine.CompileRecordFilter(*filter, fields, configengine.RecordFilterCandidate)
	if err != nil || len(nodes) != 5 || nodes[1].Op != "true" || nodes[3].Op != "true" || nodes[4].FieldID != "native" {
		t.Fatalf("candidate nodes = %+v, err %v", nodes, err)
	}
	nodes, err = configengine.CompileRecordFilter(*filter, fields, configengine.RecordFilterComputed)
	if err != nil || len(nodes) != 5 || !nodes[1].Formula || !nodes[3].Formula || string(nodes[3].Value) != "9007199254740991.00001" || nodes[4].Formula {
		t.Fatalf("computed nodes = %+v, err %v", nodes, err)
	}
	var args []any
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args)+2)
	}
	readable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(1), authzsql.Param(2))
	candidate, err := recordFilterPredicate(*filter, fields, bind, readable, configengine.RecordFilterCandidate)
	if err != nil || !strings.Contains(candidate, "true AND (true OR ") || strings.Contains(candidate, "computed.values") ||
		!slices.Equal(args, []any{"native", "false"}) {
		t.Fatalf("candidate = %s, args %v, err %v", candidate, args, err)
	}
	args = nil
	computed, err := recordFilterPredicate(*filter, fields, bind, readable, configengine.RecordFilterComputed)
	if err != nil || strings.Count(computed, "computed.values ? ") != 2 || !strings.Contains(computed, "'null'::jsonb") ||
		!strings.Contains(computed, "FROM field_defs filter_field") ||
		!slices.Equal(args, []any{"computed-empty", "computed-number", "9007199254740991.00001", "native", "false"}) {
		t.Fatalf("computed = %s, args %v, err %v", computed, args, err)
	}
	invalid := workitemquery.RecordQueryFilter{FieldID: "computed-number", Operator: "gt", Value: json.RawMessage("\"2\"")}
	if _, err := configengine.CompileRecordFilter(invalid, fields, configengine.RecordFilterCandidate); !isInvalidFormulaOperand(err) {
		t.Fatalf("candidate compiler accepted invalid formula operand: %v", err)
	}
	if _, err := configengine.CompileRecordFilter(*filter, fields, configengine.RecordFilterNative); !isInvalidFormulaOperand(err) {
		t.Fatalf("native compiler accepted formula input: %v", err)
	}
	if _, err := recordFilterPredicate(invalid, fields, bind, readable, configengine.RecordFilterCandidate); !isInvalidFormulaOperand(err) {
		t.Fatalf("candidate accepted invalid formula operand: %v", err)
	}
	if _, err := recordFilterPredicate(*filter, fields, bind, readable, configengine.RecordFilterNative); !isInvalidFormulaOperand(err) {
		t.Fatalf("native predicate accepted formula input: %v", err)
	}
}

func isInvalidFormulaOperand(err error) bool {
	public, ok := errs.As(err)
	return ok && public.Code == "invalid_record_filter"
}

func TestRecordQueryFormulaOperandsPreserveAuthorizedEmpty(t *testing.T) {
	literal := func(kind, value string) formulaExpression {
		return formulaExpression{Op: "literal", Kind: kind, Value: json.RawMessage(value)}
	}
	ref := func(id string) formulaExpression { return formulaExpression{Op: "field", FieldID: id} }
	op := func(name string, args ...formulaExpression) formulaExpression {
		return formulaExpression{Op: name, Args: args}
	}
	formula := func(id, kind string, expression formulaExpression) fieldDef {
		return fieldDef{ID: id, Kind: workitemquery.FormulaFieldKind, Formula: &formulaDefinition{ResultKind: kind, Expression: expression}}
	}
	fields := map[string][]fieldDef{"item": {
		{ID: "base", Kind: "number"}, {ID: "private", Kind: "number"},
		formula("dependent", "number", op("add", ref("base"), literal("number", `0.00001`))),
		formula("exact", "number", op("add", ref("dependent"), literal("number", `0.00001`))),
		formula("empty", "number", op("divide", literal("number", `1`), literal("number", `0`))),
		formula("hidden", "number", op("coalesce", ref("private"), literal("number", `1`))),
		formula("text", "text", literal("text", `""`)),
		formula("flag", "boolean", literal("boolean", `false`)),
		formula("date", "date", literal("date", `"2026-01-01"`)),
	}}
	values := map[string]json.RawMessage{"base": json.RawMessage(`9007199254740991`), "private": json.RawMessage(`5`)}
	rows := []recordQueryRow{
		{RecordQueryItem: workitemquery.RecordQueryItem{ID: "work-1", TypeID: "item", Values: values},
			formulaReadable: []string{"base", "dependent", "exact", "empty", "hidden", "text", "flag", "date"}},
		{RecordQueryItem: workitemquery.RecordQueryItem{ID: "work-2", TypeID: "item", Values: values}},
	}
	requested := []string{"exact", "empty", "hidden", "text", "flag", "date"}
	if err := (readAccess{}).projectQueryFormulaOperands(t.Context(), rows, fields, &requested); err != nil {
		t.Fatal(err)
	}
	want := map[string]json.RawMessage{"exact": json.RawMessage(`9007199254740991.00002`), "empty": json.RawMessage(`null`),
		"text": json.RawMessage(`""`), "flag": json.RawMessage(`false`), "date": json.RawMessage(`"2026-01-01"`)}
	if !reflect.DeepEqual(rows[0].Values, want) || rows[1].Values == nil || len(rows[1].Values) != 0 || len(values) != 2 {
		t.Fatalf("operands = %s, %s, source %s; want %s and empty map", rows[0].Values, rows[1].Values, values, want)
	}
}
