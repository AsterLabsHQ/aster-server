package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
)

func TestTypedRecordFieldValues(t *testing.T) {
	for _, test := range []struct {
		kind  string
		value string
		valid bool
	}{
		{"text", `"line one\nline two"`, true},
		{"text", `"lone\uD800"`, false},
		{"text", `"lone\uDFFF"`, false},
		{"text", `"broken pair\uD83D\u0041"`, false},
		{"text", `"valid pair\uD83D\uDE00"`, true},
		{"text", `"replacement: �, escape: \uFFFD, literal: \\uD800"`, true},
		{"multi_select", `["z","a"]`, true},
		{"multi_select", `["z","z"]`, false},
		{"multi_select", `["z",null]`, false},
		{"date", `"2024-02-29"`, true},
		{"date", `"2026-02-29"`, false},
		{"date", `"0000-01-01"`, false},
		{"date_range", `{"startDate":"2024-02-29","endDate":"2024-02-29"}`, true},
		{"date_range", `{"startDate":"2024-02-29","endDate":"2024-02-28"}`, false},
		{"date_range", `{"startDate":"2024-02-28","startDate":"2024-02-29","endDate":"2024-02-29"}`, false},
		{"date_range", `{"startDate":"2024-02-28","endDate":"2024-02-29","metadata":false}`, false},
		{"percentage", `100.000000000000000000`, true},
		{"percentage", `100.000000000000000001`, false},
		{"percentage", `-0.000000000000000001`, false},
		{"percentage", `1e-16383`, true},
		{"percentage", `1e-16384`, false},
		{"percentage", `10e1`, true},
		{"url", `"https://example.com/a%20b?q=one&x=two#section"`, true},
		{"url", `"http://[::1]:8080"`, true},
		{"url", `"//example.com"`, false},
		{"url", `"https:example.com"`, false},
		{"url", `"https://example.com:65536"`, false},
		{"url", `"https://user@example.com/"`, false},
		{"url", `"https://example.com/\u0009"`, false},
		{"url", `"https://example.com/\uD800"`, false},
		{"url", `"http://example.com\\other.example"`, false},
		{"url", `"javascript:alert(1)"`, false},
		{"member", `"member-1"`, true},
		{"member", `"a b"`, false},
		{"multi_member", `["member-1","member-2"]`, true},
		{"multi_member", `["member-1","member-1"]`, false},
	} {
		_, err := workitemcontract.ValidateFieldValue(Field{Kind: test.kind}, json.RawMessage(test.value))
		if (err == nil) != test.valid {
			t.Errorf("%s value %s produced %v", test.kind, test.value, err)
		}
	}
	for _, kind := range []string{"multi_member", "multi_select"} {
		if _, err := workitemcontract.ValidateFieldValue(Field{Kind: kind, Required: true}, json.RawMessage(`[]`)); err == nil {
			t.Errorf("required %s accepted an empty array", kind)
		}
		if _, err := workitemcontract.ValidateFieldValue(Field{Kind: kind}, json.RawMessage(`[]`)); err != nil {
			t.Errorf("optional %s rejected an empty array: %v", kind, err)
		}
	}
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = "id-" + strconv.Itoa(i)
	}
	for _, length := range []int{100, 101} {
		raw, err := json.Marshal(ids[:length])
		if err != nil {
			t.Fatal(err)
		}
		_, err = workitemcontract.ParseFieldIDList(raw)
		if (err == nil) != (length == 100) {
			t.Errorf("array with %d IDs produced %v", length, err)
		}
	}
}

func TestRichTextAndTagFieldValidation(t *testing.T) {
	maxRich := `"` + strings.Repeat("界", (workitemcontract.MaxRichTextBytes-2)/3) + "ab" + `"`
	for _, test := range []struct {
		kind     string
		value    string
		required bool
		wantCode string
	}{
		{"rich_text", `"# 标题\r\n\t<script>原文</script>"`, true, ""},
		{"rich_text", maxRich, true, ""},
		{"rich_text", maxRich[:len(maxRich)-1] + `x"`, false, "invalid_field_value"},
		{"rich_text", `" \r\n\t"`, false, ""},
		{"rich_text", `" \r\n\t"`, true, "required_field"},
		{"rich_text", `"a\u0000b"`, false, "invalid_field_value"},
		{"rich_text", `"a\u0085b"`, false, "invalid_field_value"},
		{"rich_text", `"a\uD800b"`, false, "invalid_field_value"},
		{"rich_text", `["文字"]`, false, "invalid_field_value"},
		{"tags", `["High","high","中间 空格","\uD83D\uDE00"]`, true, ""},
		{"tags", `[]`, false, ""},
		{"tags", `[]`, true, "required_field"},
		{"tags", `["重复","\u91cd\u590d"]`, false, "invalid_field_value"},
		{"tags", `["\u00a0前空格"]`, false, "invalid_field_value"},
		{"tags", `["换\t行"]`, false, "invalid_field_value"},
		{"tags", `["\uD800"]`, false, "invalid_field_value"},
		{"tags", "[\"\xff\"]", false, "invalid_field_value"},
		{"tags", `[null]`, false, "invalid_field_value"},
		{"tags", `["` + strings.Repeat("界", 64) + `"]`, false, ""},
		{"tags", `["` + strings.Repeat("界", 65) + `"]`, false, "invalid_field_value"},
	} {
		_, err := workitemcontract.ValidateFieldValue(Field{Kind: test.kind, Required: test.required}, json.RawMessage(test.value))
		if test.wantCode == "" && err == nil {
			continue
		}
		var domain *Error
		if !errors.As(err, &domain) || domain.Code != test.wantCode {
			t.Errorf("%s value of %d bytes produced %v, want code %q", test.kind, len(test.value), err, test.wantCode)
		}
	}
	labels := make([]string, 51)
	for i := range labels {
		labels[i] = "标签 " + strconv.Itoa(i)
	}
	valid, err := json.Marshal(labels[:50])
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := workitemcontract.ParseTagList(valid)
	if err != nil || !slices.Equal(parsed, labels[:50]) {
		t.Fatalf("tag parsing changed valid ordered labels: %v / %v", parsed, err)
	}
	invalid, err := json.Marshal(labels)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workitemcontract.ParseTagList(invalid); err == nil {
		t.Fatal("accepted more than 50 labels")
	}
}

func TestRichTextAndTagDefinitionDefaultsPreserveValues(t *testing.T) {
	source := strings.Repeat("<", workitemcontract.MaxRichTextBytes)
	converted, err := json.Marshal(source)
	if err != nil || len(converted) <= 1<<16 {
		t.Fatalf("expected a large JSON encoding of in-range source: %d / %v", len(converted), err)
	}
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "task", Key: "task", Name: "事项", FieldBindings: []ProjectFieldBinding{
			{FieldID: "notes", Required: true, DefaultValue: converted},
			{FieldID: "labels", Required: true, DefaultValue: json.RawMessage(` ["内测 标签", "QA", "qa"] `)},
		}}},
		Fields: []ProjectField{{ID: "notes", Key: "notes", Name: "说明", Kind: "rich_text"},
			{ID: "labels", Key: "labels", Name: "标签", Kind: "tags"}},
	}
	if err := NormalizeProjectDefinition(&config); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProjectPublication(config); err != nil {
		t.Fatal(err)
	}
	var actual string
	if err := json.Unmarshal(config.Types[0].FieldBindings[0].DefaultValue, &actual); err != nil || actual != source {
		t.Fatalf("Markdown default changed in a round trip: %v", err)
	}
	var tags []string
	if err := json.Unmarshal(config.Types[0].FieldBindings[1].DefaultValue, &tags); err != nil || !slices.Equal(tags, []string{"内测 标签", "QA", "qa"}) {
		t.Fatalf("tag default changed in a round trip: %v / %v", tags, err)
	}
}

func TestParseFieldDateRangeRequiresOneCompleteObject(t *testing.T) {
	for _, value := range []string{
		`{"startDate":"2024-02-29","endDate":"2024-02-29"`,
		`{"startDate":"2024-02-29","endDate":"2024-02-29"} null`,
	} {
		if _, err := parseFieldDateRange(json.RawMessage(value)); err == nil {
			t.Errorf("date range accepted malformed JSON %s", value)
		}
	}
}
