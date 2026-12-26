package validate

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestParseRecordDisplayCode(t *testing.T) {
	if prefix, n, ok := ParseRecordDisplayCode("BUG-9223372036854775807"); !ok || prefix != "BUG" || n != 9223372036854775807 {
		t.Fatalf("maximum code = %q, %d, %v", prefix, n, ok)
	}
	for _, code := range []string{"BUG-9223372036854775808", "BUG-0", "BUG-01", "bug-1", "ABCDEFGHIJKLM-1"} {
		if _, _, ok := ParseRecordDisplayCode(code); ok {
			t.Errorf("accepted %q", code)
		}
	}
}

func TestDateValidationRejectsYearZero(t *testing.T) {
	if ValidRequiredDate("0000-01-01") {
		t.Fatal("ValidRequiredDate must reject year 0000")
	}
	if ValidScheduleDate("0000-01-01") {
		t.Fatal("ValidScheduleDate must reject year 0000")
	}
	if !ValidScheduleDate("") {
		t.Fatal("ValidScheduleDate must accept empty string")
	}
	if ValidRequiredDate("") {
		t.Fatal("ValidRequiredDate must reject empty string")
	}
	if !ValidRequiredDate("2026-12-10") || !ValidScheduleDate("2026-12-10") {
		t.Fatal("valid ISO date should be accepted")
	}
	if ValidRequiredDate("2026-02-30") {
		t.Fatal("invalid calendar date must be rejected")
	}
}

func TestValidDefinitionIDs(t *testing.T) {
	if !ValidDefinitionIDs([]string{"alpha", "beta_1", "gamma-2.3"}, 3) {
		t.Fatal("valid unique IDs should pass")
	}
	if ValidDefinitionIDs([]string{"alpha", "alpha"}, 3) {
		t.Fatal("duplicate IDs must fail")
	}
	if ValidDefinitionIDs([]string{"a", "b"}, 1) {
		t.Fatal("count exceeding limit must fail")
	}
	if ValidDefinitionIDs([]string{"bad id"}, 3) {
		t.Fatal("invalid identifier characters must fail")
	}
}

func TestJSONValuesEqualAndChangedRecordFields(t *testing.T) {
	if !JSONValuesEqual(json.RawMessage(`{"b":1.0,"a":["x","y"]}`), json.RawMessage(`{"a": ["x", "y"], "b": 1}`)) {
		t.Fatal("semantically identical JSON must compare equal")
	}
	if JSONValuesEqual(json.RawMessage(`["a","b"]`), json.RawMessage(`["b","a"]`)) {
		t.Fatal("arrays in different order must differ")
	}
	before := map[string]json.RawMessage{
		"range": json.RawMessage(`{"endDate": "2026-05-10", "startDate": "2026-05-01"}`),
		"tags":  json.RawMessage(`["a", "b"]`),
		"score": json.RawMessage(`10.0`),
	}
	after := map[string]json.RawMessage{
		"range": json.RawMessage(`{"startDate":"2026-05-01","endDate":"2026-05-10"}`),
		"tags":  json.RawMessage(`["a","b"]`),
		"score": json.RawMessage(`10`),
	}
	if changed := ChangedRecordFields(before, after); len(changed) != 0 {
		t.Fatalf("expected no changed fields, got %v", changed)
	}
	after["tags"] = json.RawMessage(`["a","c"]`)
	if changed := ChangedRecordFields(before, after); !slices.Equal(changed, []string{"tags"}) {
		t.Fatalf("expected [tags], got %v", changed)
	}
}

func TestNormalizeCanonicalJSONNumber(t *testing.T) {
	cases := map[string]string{
		"0":        "0",
		"-0.00":    "0",
		"100.00":   "1e2",
		"0.050":    "5e-2",
		"-12.3400": "-1234e-2",
	}
	for input, want := range cases {
		got, err := NormalizeCanonicalJSONNumber(input)
		if err != nil || got != want {
			t.Fatalf("NormalizeCanonicalJSONNumber(%q) = (%q, %v), want (%q, nil)", input, got, err, want)
		}
	}
}
