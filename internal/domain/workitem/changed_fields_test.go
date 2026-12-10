package workitem

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestChangedRecordFieldsSemanticJSONEquality(t *testing.T) {
	before := map[string]json.RawMessage{
		"window":      json.RawMessage(`{"endDate": "2026-12-10", "startDate": "2026-12-01"}`),
		"modules":     json.RawMessage(`["m1", "m2"]`),
		"labels":      json.RawMessage(`["alpha", "beta"]`),
		"attachments": json.RawMessage(`["att-1", "att-2"]`),
		"score":       json.RawMessage(`100.0`),
		"changed_num": json.RawMessage(`10`),
	}
	after := map[string]json.RawMessage{
		"window":      json.RawMessage(`{"startDate":"2026-12-01","endDate":"2026-12-10"}`),
		"modules":     json.RawMessage(`["m1","m2"]`),
		"labels":      json.RawMessage(`["alpha","beta"]`),
		"attachments": json.RawMessage(`["att-1","att-2"]`),
		"score":       json.RawMessage(`1e2`),
		"changed_num": json.RawMessage(`11`),
	}
	got := changedRecordFields(before, after)
	if !slices.Equal(got, []string{"changed_num"}) {
		t.Fatalf("expected only changed_num to differ semantically, got %v", got)
	}

	// Order change inside arrays is a real semantic change.
	reordered := map[string]json.RawMessage{
		"modules": json.RawMessage(`["m2","m1"]`),
	}
	if !slices.Equal(changedRecordFields(map[string]json.RawMessage{"modules": before["modules"]}, reordered), []string{"modules"}) {
		t.Fatal("array element reorder must be detected as changed")
	}

	// Added and removed keys are detected.
	added := changedRecordFields(map[string]json.RawMessage{}, map[string]json.RawMessage{"a": json.RawMessage(`1`)})
	if !slices.Equal(added, []string{"a"}) {
		t.Fatalf("expected added key [a], got %v", added)
	}
	removed := changedRecordFields(map[string]json.RawMessage{"a": json.RawMessage(`1`)}, map[string]json.RawMessage{})
	if !slices.Equal(removed, []string{"a"}) {
		t.Fatalf("expected removed key [a], got %v", removed)
	}
}
