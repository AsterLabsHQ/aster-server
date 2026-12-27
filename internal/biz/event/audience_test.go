package event

import (
	"encoding/json"
	"testing"
)

func TestCustomerAudience(t *testing.T) {
	for _, tc := range []struct {
		match, op, value, operand string
		visible                   bool
	}{
		{"always", "", "", "", false},
		{"all", "", "", "", false},
		{"any", "", "", "", false},
		{"unknown", "", "", "", false},
		{"all", "is_empty", "", "", false},
		{"any", "is_empty", "null", "", false},
		{"any", "is_empty", `""`, "", false},
		{"any", "is_empty", `[]`, "", true},
		{"any", "is_not_empty", `false`, "", false},
		{"all", "is_not_empty", "0", "", false},
		{"all", "equals", `"alpha"`, `"beta"`, true},
		{"all", "equals", "1.0", "1", false},
		{"any", "equals", "100e-2", "1", false},
		{"any", "equals", "9007199254740992", "9007199254740993", true},
		{"any", "equals", `"1"`, "1", true},
		{"any", "not_equals", "null", "1", true},
		{"any", "not_equals", `""`, "1", true},
		{"all", "not_equals", `true`, "1", false},
		{"all", "not_equals", `true`, "true", true},
	} {
		e, f := snapshotExample(t, "work_item.created")
		if tc.value != "" {
			f.Record.Values["x"] = json.RawMessage(tc.value)
		}
		r := VisibilityRule{Match: tc.match}
		if tc.op != "" {
			r.Conditions = []VisibilityCondition{{FieldID: "x", Operator: tc.op, Value: json.RawMessage(tc.operand)}}
		}
		f.Record.Type.Rules = []VisibilityRule{r}
		got, err := CustomerSnapshot(snapshotJSON(t, e), f)
		if err != nil || (got != nil) != tc.visible {
			t.Errorf("case %+v visible=%t, err=%v", tc, got != nil, err)
		}
	}
	for _, match := range []string{"any", "all"} {
		e, f := snapshotExample(t, "work_item.created")
		f.Record.Type.Rules = []VisibilityRule{{Match: match, Conditions: []VisibilityCondition{
			{FieldID: "x", Operator: "is_empty"}, {FieldID: "y", Operator: "is_not_empty"},
		}}}
		raw := snapshotJSON(t, e)
		if got, err := CustomerSnapshot(raw, f); err != nil || (got != nil) != (match == "all") {
			t.Errorf("mixed %s: %v", match, err)
		}
		f.Record.Type.Rules = append(f.Record.Type.Rules, VisibilityRule{Match: "always"})
		if got, _ := CustomerSnapshot(raw, f); got != nil {
			t.Error("later matching rule did not deny")
		}
	}
}
