package model

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNormalizePresetFields(t *testing.T) {
	name, err := normalizePresetName("  Release Bug  ")
	if err != nil || name != "Release Bug" {
		t.Fatalf("normalizePresetName = (%q, %v), want (%q, nil)", name, err, "Release Bug")
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 101), "bad\x00name"} {
		if _, err := normalizePresetName(bad); !errs.HasCode(err, "invalid_preset_name") {
			t.Fatalf("normalizePresetName(%q) err = %v, want invalid_preset_name", bad, err)
		}
	}

	desc, err := normalizePresetDescription("  " + strings.Repeat("中", 1000) + "  ")
	if err != nil || len([]rune(desc)) != 1000 {
		t.Fatalf("normalizePresetDescription valid 1000 runes failed: len=%d err=%v", len([]rune(desc)), err)
	}
	for _, bad := range []string{strings.Repeat("x", 1001), "bad\x00desc"} {
		if _, err := normalizePresetDescription(bad); !errs.HasCode(err, "invalid_preset_description") {
			t.Fatalf("normalizePresetDescription(%d) err = %v, want invalid_preset_description", len(bad), err)
		}
	}

	title, err := normalizePresetTitle("   ")
	if err != nil || title != "" {
		t.Fatalf("normalizePresetTitle blank = (%q, %v), want (\"\", nil)", title, err)
	}
	title, err = normalizePresetTitle("  Default Title  ")
	if err != nil || title != "Default Title" {
		t.Fatalf("normalizePresetTitle trimmed = (%q, %v), want (%q, nil)", title, err, "Default Title")
	}
	for _, bad := range []string{strings.Repeat("t", 201), "bad\x00title"} {
		if _, err := normalizePresetTitle(bad); !errs.HasCode(err, "invalid_title") {
			t.Fatalf("normalizePresetTitle(%d) err = %v, want invalid_title", len(bad), err)
		}
	}
}

func TestNormalizeRecordPresetInput(t *testing.T) {
	const recordID = "019b76da-a800-7afb-8cc7-19e3a0ae7731"
	direct, err := (CreateRecordPresetInput{TypeID: "story", Name: " test ", Description: " d ", Title: " t "}).Normalize()
	if err != nil || direct.Name != "test" || direct.Description != "d" || direct.Title != "t" {
		t.Fatalf("direct = %+v, %v", direct, err)
	}
	for _, tc := range []struct {
		input CreateRecordPresetInput
		code  string
	}{
		{CreateRecordPresetInput{SourceRecordID: recordID}, ""},
		{CreateRecordPresetInput{}, "invalid_preset"},
		{CreateRecordPresetInput{TypeID: "story", SourceRecordID: recordID}, "invalid_preset"},
		{CreateRecordPresetInput{SourceRecordID: recordID, Values: map[string]json.RawMessage{}}, "invalid_preset"},
		{CreateRecordPresetInput{SourceRecordID: recordID, Title: "title"}, "invalid_preset"},
		{CreateRecordPresetInput{TypeID: "bad type"}, "invalid_identifier"},
		{CreateRecordPresetInput{SourceRecordID: "bad"}, "invalid_identifier"},
	} {
		tc.input.Name = "test"
		_, err := tc.input.Normalize()
		if tc.code == "" && err != nil || tc.code != "" && !errs.HasCode(err, tc.code) {
			t.Fatalf("normalize %+v = %v, want %q", tc.input, err, tc.code)
		}
	}
	name, desc, title := " test ", "   ", " t "
	update, err := (UpdateRecordPresetInput{Revision: 1, Name: &name, Description: &desc, Title: &title}).Normalize()
	if err != nil || *update.Name != "test" || *update.Description != "" || *update.Title != "t" || name != " test " {
		t.Fatalf("update = %+v, %v", update, err)
	}
	if _, err := (UpdateRecordPresetInput{}).Normalize(); !errs.HasCode(err, "invalid_revision") {
		t.Fatalf("zero revision = %v", err)
	}
	if _, err := (UpdateRecordPresetInput{Revision: 1}).Normalize(); !errs.HasCode(err, "invalid_update") {
		t.Fatalf("empty patch = %v", err)
	}
}

func TestRecordPresetMutation(t *testing.T) {
	current := RecordPreset{CreatedBy: "owner", Revision: 2}
	if err := current.RequireMutation("owner", false, 2); err != nil {
		t.Fatal(err)
	}
	if err := current.RequireMutation("other", true, 2); err != nil {
		t.Fatal(err)
	}
	if err := current.RequireMutation("other", false, 1); !errs.HasCode(err, "record_preset_forbidden") {
		t.Fatalf("revision leaked to non-owner: %v", err)
	}
	if err := current.RequireMutation("other", true, 1); !errs.HasCode(err, "stale_revision") {
		t.Fatalf("stale update = %v", err)
	}
	if err := RequireRecordPresetCapacity(199); err != nil {
		t.Fatal(err)
	}
	if err := RequireRecordPresetCapacity(200); !errs.HasCode(err, "record_preset_limit_exceeded") {
		t.Fatalf("project capacity = %v", err)
	}
}

func TestNormalizeAndEncodePresetValues(t *testing.T) {
	fields := map[string]configmodel.Field{
		"title":    {ID: "title", Kind: "text", Required: true},
		"files":    {ID: "files", Kind: AttachmentFieldKind},
		"computed": {ID: "computed", Kind: FormulaFieldKind},
	}
	values, err := NormalizePresetValues(fields, map[string]json.RawMessage{"title": json.RawMessage("null")})
	if err != nil || len(values) != 0 || !fields["title"].Required {
		t.Fatalf("partial values = %v, %v", values, err)
	}
	for id, code := range map[string]string{"gone": "unknown_field", "files": "preset_field_unsupported", "computed": "formula_field_read_only"} {
		if _, err := NormalizePresetValues(fields, map[string]json.RawMessage{id: json.RawMessage("null")}); !errs.HasCode(err, code) {
			t.Fatalf("field %s = %v, want %s", id, err, code)
		}
	}
	if _, err := NormalizePresetValues(fields, map[string]json.RawMessage{"computed": json.RawMessage("12")}); !errs.HasCode(err, "formula_field_read_only") {
		t.Fatalf("formula overwrite = %v", err)
	}
	raw, err := EncodePresetValues(nil)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("empty values = %s, %v", raw, err)
	}
	for i := 0; i <= maxRecordPresetFields; i++ {
		values[strconv.Itoa(i)] = json.RawMessage("1")
	}
	if _, err := NormalizePresetValues(fields, values); !errs.HasCode(err, "invalid_fields") {
		t.Fatalf("field count = %v", err)
	}
	if _, err := EncodePresetValues(values); !errs.HasCode(err, "invalid_fields") {
		t.Fatalf("merged field count = %v", err)
	}
	large := json.RawMessage(strconv.Quote(strings.Repeat("x", maxRecordPresetValuesBytes)))
	if _, err := EncodePresetValues(map[string]json.RawMessage{"title": large}); !errs.HasCode(err, "invalid_fields") {
		t.Fatalf("size = %v", err)
	}
}

func TestRecordPresetReplacementRespectsFieldWrites(t *testing.T) {
	current := RecordPreset{Values: map[string]json.RawMessage{
		"a": json.RawMessage("1.0"), "hidden": json.RawMessage("2"), "readonly": json.RawMessage("3"),
	}}
	access := map[string]CopyFieldAccess{
		"a": {Readable: true, Writable: true}, "hidden": {Writable: true}, "readonly": {Readable: true},
	}
	patch := UpdateRecordPresetInput{Values: map[string]json.RawMessage{"a": json.RawMessage("1")}}
	if _, changed := patch.Apply(current, false, access); changed || len(patch.Values) != 1 {
		t.Fatalf("semantic no-op changed the preset or input: %+v", patch)
	}
	clear(patch.Values)
	next, changed := patch.Apply(current, false, access)
	if !changed || len(next.Values) != 2 || string(next.Values["hidden"]) != "2" || string(next.Values["readonly"]) != "3" {
		t.Fatalf("partial replacement = %+v, changed = %t", next, changed)
	}
	if next, changed := patch.Apply(current, true, nil); !changed || len(next.Values) != 0 {
		t.Fatalf("admin clear = %+v, changed = %t", next, changed)
	}
}

func TestApplyRecordPresetToCreate(t *testing.T) {
	preset := RecordPreset{TypeID: "story", Title: "Default", Values: map[string]json.RawMessage{
		"a": json.RawMessage(`"a"`), "b": json.RawMessage(`"b"`), "hidden": json.RawMessage(`"c"`), "gone": json.RawMessage(`"d"`),
	}}
	cfg := RecordCopyContext{
		Definition: configmodel.ProjectDefinition{Fields: []configmodel.ProjectField{
			{ID: "a", Kind: "text"}, {ID: "b", Kind: "text"}, {ID: "hidden", Kind: "text"},
		}},
		Kind: configmodel.ProjectWorkItemType{ID: "story", FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "a"}, {FieldID: "b"}, {FieldID: "hidden"},
		}},
		FieldAccess: map[string]CopyFieldAccess{
			"a": {Readable: true, Writable: true}, "b": {Readable: true, Writable: true}, "gone": {Readable: true, Writable: true},
		},
	}
	input := CreateWorkItemInput{TypeID: "story", PresetID: "preset", Values: map[string]json.RawMessage{"a": json.RawMessage("null")}}
	next, err := preset.ApplyTo(input, cfg)
	if err != nil || next.Title != "Default" || next.PresetID != "" || len(next.Values) != 2 ||
		string(next.Values["a"]) != "null" || string(next.Values["b"]) != `"b"` || len(input.Values) != 1 {
		t.Fatalf("preset defaults = %+v, %v", next, err)
	}
	input.Title = " Custom "
	if next, err := preset.ApplyTo(input, cfg); err != nil || next.Title != "Custom" {
		t.Fatalf("override title = %q, %v", next.Title, err)
	}
	input.TypeID = "bug"
	if _, err := preset.ApplyTo(input, cfg); !errs.HasCode(err, "record_preset_type_mismatch") {
		t.Fatalf("type mismatch = %v", err)
	}
}
