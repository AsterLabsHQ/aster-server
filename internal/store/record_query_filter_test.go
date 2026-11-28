package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeRecordQueryFilter(t *testing.T) {
	leaf := RecordQueryFilter{FieldID: "measure", Operator: "eq", Value: json.RawMessage(`0.0900719925474099300e17`)}
	input := RecordQueryFilter{All: []RecordQueryFilter{{Any: []RecordQueryFilter{leaf}}}}
	result, err := normalizeRecordQueryFilter(&input)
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
			_, err := normalizeRecordQueryFilter(&test)
			var domain *Error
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
	fields := map[string]recordFilterField{"sensitive": {kind: "boolean"}, "text": {kind: "text"}, "number": {kind: "number"}}
	var args []any
	statement, err := recordFilterPredicate(filter, fields, func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args)+4)
	})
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
		field    recordFilterField
		operator string
		value    json.RawMessage
	}{
		{recordFilterField{kind: "select", options: []string{"current"}}, "eq", json.RawMessage(`"retired"`)},
		{recordFilterField{kind: "select", options: []string{"current"}}, "contains", json.RawMessage(`"current"`)},
		{recordFilterField{kind: "boolean"}, "gt", json.RawMessage(`false`)},
		{recordFilterField{kind: "boolean"}, "eq", json.RawMessage(`"false"`)},
		{recordFilterField{kind: "number"}, "lte", json.RawMessage(`"14"`)},
		{recordFilterField{kind: attachmentFieldKind}, "contains", json.RawMessage(`"file-id"`)},
		{recordFilterField{kind: attachmentFieldKind}, "eq", json.RawMessage(`["file-id"]`)},
	} {
		_, _, err := recordFilterOperand(RecordQueryFilter{Operator: test.operator, Value: test.value}, test.field)
		if err == nil {
			t.Fatalf("accepted invalid %s comparison for %s with %s", test.operator, test.field.kind, test.value)
		}
	}
	for _, operator := range []string{"is_set", "is_empty"} {
		kind, value, err := recordFilterOperand(RecordQueryFilter{Operator: operator}, recordFilterField{kind: attachmentFieldKind})
		if err != nil || kind != "array" || value != "" {
			t.Fatalf("attachment %s returned kind %q, value %q, error %v", operator, kind, value, err)
		}
	}
}
