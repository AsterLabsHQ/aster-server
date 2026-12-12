package workitem

import (
	"encoding/json"
	"errors"
	"fmt"
	"ones.local/backend/internal/kernel/authzsql"
	"ones.local/backend/internal/kernel/configengine"
	"ones.local/backend/internal/platform/errs"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeRecordQueryFilter(t *testing.T) {
	leaf := RecordQueryFilter{FieldID: "measure", Operator: "eq", Value: json.RawMessage(`0.0900719925474099300e17`)}
	input := RecordQueryFilter{All: []RecordQueryFilter{{Any: []RecordQueryFilter{leaf}}}}
	result, err := configengine.NormalizeRecordQueryFilter(&input)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(result.All[0].Any[0].Value); got != "9007199254740993" {
		t.Fatalf("exact numeric filter operand = %s", got)
	}
	if string(input.All[0].Any[0].Value) != string(leaf.Value) {
		t.Fatal("normalization changed caller input")
	}
	deep := leaf
	for range 4 {
		deep = RecordQueryFilter{Any: []RecordQueryFilter{deep}}
	}
	wide := RecordQueryFilter{All: make([]RecordQueryFilter, 32)}
	for i := range wide.All {
		wide.All[i] = leaf
	}
	tests := map[string]RecordQueryFilter{
		"empty group":           {All: []RecordQueryFilter{}},
		"mixed node":            {Any: []RecordQueryFilter{leaf}, Operator: "is_set"},
		"multiple groups":       {All: []RecordQueryFilter{leaf}, Any: []RecordQueryFilter{leaf}},
		"null operand":          {FieldID: "field", Operator: "eq", Value: json.RawMessage(`null`)},
		"presence with operand": {FieldID: "field", Operator: "is_empty", Value: json.RawMessage(`false`)},
		"unsafe text":           {FieldID: "field", Operator: "contains", Value: json.RawMessage(`"a\u0000b"`)},
		"number overflow":       {FieldID: "field", Operator: "gt", Value: json.RawMessage(`1e131072`)},
		"number underflow":      {FieldID: "field", Operator: "gt", Value: json.RawMessage(`1e-16384`)},
		"too deep":              deep,
		"too many nodes":        wide,
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := configengine.NormalizeRecordQueryFilter(&test)
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "invalid_record_filter" {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestRecordQueryFilterPredicateGuardsLeaves(t *testing.T) {
	filter := RecordQueryFilter{Any: []RecordQueryFilter{
		{FieldID: "sensitive", Operator: "is_empty"},
		{FieldID: "text", Operator: "contains", Value: json.RawMessage(`"_%'Hello"`)},
		{FieldID: "number", Operator: "gt", Value: json.RawMessage(`9007199254740993`)},
	}}
	fields := map[string]configengine.RecordFilterField{"sensitive": {Kind: "boolean"}, "text": {Kind: "text"}, "number": {Kind: "number"}}
	var args []any
	statement, err := configengine.RecordFilterPredicateInMode(filter, fields, func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args)+4)
	}, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)), configengine.RecordFilterNative)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{"sensitive", "text", "_%'Hello", "number", "9007199254740993"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("bound args = %v, want %v", args, want)
	}
	if strings.Count(statement, "record_role_assignments") != 3 || strings.Contains(statement, "_%'Hello") ||
		!strings.Contains(statement, "strpos(lower(") || !strings.Contains(statement, "> $9::jsonb") {
		t.Fatalf("unexpected filter SQL: %s", statement)
	}
	for _, test := range []struct {
		field    configengine.RecordFilterField
		operator string
		value    json.RawMessage
	}{
		{configengine.RecordFilterField{Kind: "select", Options: []string{"current"}}, "eq", json.RawMessage(`"retired"`)},
		{configengine.RecordFilterField{Kind: "select", Options: []string{"current"}}, "contains", json.RawMessage(`"current"`)},
		{configengine.RecordFilterField{Kind: "boolean"}, "gt", json.RawMessage(`false`)},
		{configengine.RecordFilterField{Kind: "boolean"}, "eq", json.RawMessage(`"false"`)},
		{configengine.RecordFilterField{Kind: "number"}, "lte", json.RawMessage(`"14"`)},
		{configengine.RecordFilterField{Kind: "attachment"}, "contains", json.RawMessage(`"file-id"`)},
		{configengine.RecordFilterField{Kind: "attachment"}, "eq", json.RawMessage(`["file-id"]`)},
	} {
		_, _, err := configengine.RecordFilterOperand(RecordQueryFilter{Operator: test.operator, Value: test.value}, test.field)
		if err == nil {
			t.Fatalf("accepted invalid %s comparison for %s with %s", test.operator, test.field.Kind, test.value)
		}
	}
	for _, operator := range []string{"is_set", "is_empty"} {
		kind, value, err := configengine.RecordFilterOperand(RecordQueryFilter{Operator: operator}, configengine.RecordFilterField{Kind: "attachment"})
		if err != nil || kind != "array" || value != "" {
			t.Fatalf("attachment %s returned kind %q, value %q, error %v", operator, kind, value, err)
		}
	}
}
