package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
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

func TestRecordPresetInputs(t *testing.T) {
	const source = "019b76da-a800-7afb-8cc7-19e3a0ae7731"
	values := map[string]json.RawMessage{"summary": json.RawMessage(`"note"`)}
	direct, err := (CreateRecordPresetInput{TypeID: "bug", Name: " A ", Title: " B ", Description: " C ", Values: values}).Normalize()
	if err != nil || direct.Name != "A" || direct.Title != "B" || direct.Description != "C" {
		t.Fatalf("direct preset = %+v, %v", direct, err)
	}
	if _, err := (CreateRecordPresetInput{SourceRecordID: source, Name: "A"}).Normalize(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		input CreateRecordPresetInput
		code  string
	}{
		{CreateRecordPresetInput{Name: "A"}, "invalid_preset"},
		{CreateRecordPresetInput{Name: "A", SourceRecordID: source, TypeID: "story"}, "invalid_preset"},
		{CreateRecordPresetInput{Name: "A", SourceRecordID: source, Title: " "}, "invalid_preset"},
		{CreateRecordPresetInput{Name: "A", SourceRecordID: source, Values: map[string]json.RawMessage{}}, "invalid_preset"},
		{CreateRecordPresetInput{Name: "A", SourceRecordID: "x"}, "invalid_identifier"},
		{CreateRecordPresetInput{Name: "A", TypeID: "bad id"}, "invalid_identifier"},
		{CreateRecordPresetInput{Name: "A", TypeID: "bug", Values: map[string]json.RawMessage{"f": json.RawMessage("null")}}, "invalid_fields"},
	} {
		if _, err := test.input.Normalize(); !errs.HasCode(err, test.code) {
			t.Fatalf("create %+v: %v, want %s", test.input, err, test.code)
		}
	}
	if _, err := (UpdateRecordPresetInput{}).Normalize(); !errs.HasCode(err, "invalid_revision") {
		t.Fatalf("zero revision = %v", err)
	}
	if _, err := (UpdateRecordPresetInput{Revision: 1}).Normalize(); !errs.HasCode(err, "invalid_update") {
		t.Fatalf("empty patch = %v", err)
	}
	name, title, description := " A ", " ", " B "
	update, err := (UpdateRecordPresetInput{Revision: 1, Name: &name, Title: &title, Description: &description}).Normalize()
	if err != nil || *update.Name != "A" || *update.Title != "" || *update.Description != "B" || name != " A " {
		t.Fatalf("normalized patch = %+v, %v", update, err)
	}
}

func TestRecordPresetReplacementPresence(t *testing.T) {
	title := "Updated"
	patch := UpdateRecordPresetInput{Revision: 1, Title: &title}
	raw, err := json.Marshal(patch)
	if err != nil || strings.Contains(string(raw), `"values"`) {
		t.Fatalf("omitted replacement = %s, %v", raw, err)
	}
	patch.Values = map[string]json.RawMessage{}
	raw, err = json.Marshal(patch)
	if err != nil || !strings.Contains(string(raw), `"values":{}`) {
		t.Fatalf("explicit clear = %s, %v", raw, err)
	}
}

func TestRecordPresetGuards(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "creator")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	input := CreateWorkItemInput{PresetID: "preset"}
	if title, err := input.CreationTitle(Actor{Subject: member}); err != nil || title != "" {
		t.Fatalf("defer preset title: %q, %v", title, err)
	}
	if _, err := input.CreationTitle(Actor{Subject: app}); !errs.HasCode(err, "application_operation_forbidden") {
		t.Fatalf("application preset use = %v", err)
	}
	if err := input.RequireResolvedPreset(); !errs.HasCode(err, "invalid_preset") {
		t.Fatalf("unresolved preset = %v", err)
	}
	input.Title = " "
	if _, err := input.CreationTitle(Actor{Subject: member}); !errs.HasCode(err, "invalid_title") {
		t.Fatalf("explicit whitespace title = %v", err)
	}
	if _, err := (CreateWorkItemInput{}).CreationTitle(Actor{Subject: member}); !errs.HasCode(err, "invalid_title") {
		t.Fatalf("missing ordinary title = %v", err)
	}
	current := RecordPreset{CreatedBy: "creator", Revision: 2}
	for _, test := range []struct {
		member           string
		admin, canCreate bool
		revision         int64
		code             string
	}{
		{"creator", false, true, 2, ""},
		{"admin", true, false, 2, ""},
		{"creator", false, false, 2, "record_action_forbidden"},
		{"other", false, true, 1, "record_preset_forbidden"},
		{"creator", false, true, 1, "stale_revision"},
		{"admin", true, true, 1, "stale_revision"},
	} {
		err := current.RequireMutation(test.member, test.admin, test.canCreate, test.revision)
		if test.code == "" && err != nil || test.code != "" && !errs.HasCode(err, test.code) {
			t.Fatalf("mutation %+v: %v", test, err)
		}
	}
	if RequirePresetCapacity(199) != nil || !errs.HasCode(RequirePresetCapacity(200), "record_preset_limit_exceeded") {
		t.Fatal("incorrect project preset limit")
	}
}

func TestRecordPresetValuesAndCopy(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{
		ID: "story",
		FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "summary", Required: true},
			{FieldID: "points", DefaultValue: json.RawMessage("3")},
			{FieldID: "priority", DefaultValue: json.RawMessage(`"low"`)},
			{FieldID: "owner"}, {FieldID: "files"}, {FieldID: "formula"}, {FieldID: "secret"}, {FieldID: "locked"},
		},
	}
	def := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{kind},
		Fields: []configmodel.ProjectField{
			{ID: "summary", Kind: "text"}, {ID: "points", Kind: "number"},
			{ID: "priority", Kind: "select", Options: []configmodel.Option{{ID: "low"}, {ID: "high", Disabled: true}}},
			{ID: "owner", Kind: "member"}, {ID: "files", Kind: "attachment"}, {ID: "formula", Kind: "formula"},
			{ID: "secret", Kind: "text"}, {ID: "locked", Kind: "text"},
		},
	}
	for _, test := range []struct{ id, raw, code string }{
		{"unknown", "1", "unknown_field"},
		{"priority", `"high"`, "field_option_disabled"},
		{"files", "[]", "invalid_preset"},
		{"formula", "1", "formula_field_read_only"},
		{"points", `"bad"`, "invalid_field_value"},
	} {
		if _, err := ValidatePresetValues(def, kind, map[string]json.RawMessage{test.id: json.RawMessage(test.raw)}); !errs.HasCode(err, test.code) {
			t.Fatalf("validate %s: %v, want %s", test.id, err, test.code)
		}
	}
	members, err := ValidatePresetValues(def, kind, map[string]json.RawMessage{"owner": json.RawMessage(`"lin"`)})
	if _, found := members["lin"]; err != nil || !found {
		t.Fatalf("incomplete preset members = %v, %v", members, err)
	}
	source := Record{TypeID: "story", Title: "Saved", Values: map[string]json.RawMessage{
		"summary": json.RawMessage(`"original"`), "points": json.RawMessage("8"),
		"priority": json.RawMessage(`"high"`), "owner": json.RawMessage(`"former"`),
		"files": json.RawMessage("[]"), "formula": json.RawMessage("3"), "removed": json.RawMessage("1"),
		"secret": json.RawMessage(`"private"`), "locked": json.RawMessage(`"read only"`),
	}}
	cfg := RecordCopyContext{Kind: kind, Definition: def, FieldAccess: make(map[string]CopyFieldAccess)}
	for id := range source.Values {
		cfg.FieldAccess[id] = CopyFieldAccess{Readable: id != "secret", Writable: id != "locked"}
	}
	preset := (CreateRecordPresetInput{Name: "Test"}).FromSource(source, cfg)
	if preset.Title != source.Title || preset.TypeID != source.TypeID || len(preset.Values) != 2 || string(preset.Values["points"]) != "8" {
		t.Fatalf("copied preset = %+v", preset)
	}

	preset.Values = source.Values
	input := CreateWorkItemInput{TypeID: "story", PresetID: "id", Values: map[string]json.RawMessage{"points": json.RawMessage("null")}}
	applied, err := preset.ApplyTo(input, cfg)
	if err != nil || applied.RequireResolvedPreset() != nil || applied.Title != source.Title || len(applied.Values) != 2 {
		t.Fatalf("applied input = %+v, %v", applied, err)
	}
	final, err := RecordDefaults(applied.Values, def, kind)
	if err != nil || len(final) != 2 || string(final["summary"]) != `"original"` || string(final["priority"]) != `"low"` {
		t.Fatalf("values after defaults = %v, %v", final, err)
	}
	if string(preset.Values["points"]) != "8" || len(input.Values) != 1 {
		t.Fatal("applying a preset mutated the request or saved values")
	}
	input.Title = "Override"
	input.Values["summary"] = json.RawMessage(`"new"`)
	applied, err = preset.ApplyTo(input, cfg)
	if err != nil || applied.Title != input.Title || string(applied.Values["summary"]) != `"new"` {
		t.Fatalf("explicit values = %+v, %v", applied, err)
	}
	input.TypeID = "bug"
	if _, err := preset.ApplyTo(input, cfg); !errs.HasCode(err, "record_preset_type_mismatch") {
		t.Fatalf("wrong type = %v", err)
	}
	if _, err := (RecordPreset{TypeID: "bug"}).ApplyTo(CreateWorkItemInput{TypeID: "bug"}, cfg); !errs.HasCode(err, "invalid_title") {
		t.Fatalf("missing effective title = %v", err)
	}
}

func TestRecordPresetEmptyListsOverrideDefaults(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{
		ID: "story",
		FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "labels", DefaultValue: json.RawMessage(`["low"]`)},
			{FieldID: "team", DefaultValue: json.RawMessage(`["lin"]`)},
			{FieldID: "rows"},
		},
	}
	def := configmodel.ProjectDefinition{Fields: []configmodel.ProjectField{
		{ID: "labels", Kind: "multi_select", Options: []configmodel.Option{{ID: "low"}}},
		{ID: "team", Kind: "multi_member"},
		{ID: "rows", Kind: CompoundFieldKind, Children: []configmodel.CompoundFieldChild{{ID: "label", Kind: "text"}}},
	}}
	preset := RecordPreset{TypeID: kind.ID, Title: "Empty", Values: map[string]json.RawMessage{
		"labels": json.RawMessage("[]"), "team": json.RawMessage("[]"), "rows": json.RawMessage("[]"),
	}}
	if _, err := ValidatePresetValues(def, kind, preset.Values); err != nil {
		t.Fatal(err)
	}
	cfg := RecordCopyContext{Kind: kind, Definition: def, Admin: true}
	applied, err := preset.ApplyTo(CreateWorkItemInput{TypeID: kind.ID}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	values, err := RecordDefaults(applied.Values, def, kind)
	if err != nil {
		t.Fatal(err)
	}
	for id := range preset.Values {
		if string(values[id]) != "[]" {
			t.Fatalf("%s = %s, want []", id, values[id])
		}
	}
}

func TestRecordPresetReplacementAndLimits(t *testing.T) {
	current := RecordPreset{Name: "A", Values: map[string]json.RawMessage{"public": json.RawMessage("1"), "secret": json.RawMessage("2")}}
	readable := map[string]bool{"public": true}
	same := UpdateRecordPresetInput{Values: map[string]json.RawMessage{"public": json.RawMessage("1.0")}}
	plan := current.PlanUpdate(same, false, readable)
	if plan.Changed || len(same.Values) != 1 || len(plan.Assignments) != 0 {
		t.Fatal("equivalent visible patch changed the preset or modified the request")
	}
	same.Values["other"] = json.RawMessage("3")
	plan = current.PlanUpdate(same, false, readable)
	if !plan.Changed || len(plan.Assignments) != 1 || string(plan.Assignments["other"]) != "3" || string(plan.Next.Values["public"]) != "1" {
		t.Fatalf("visible round-trip = %+v", plan)
	}
	same.Values["secret"] = json.RawMessage("2")
	plan = current.PlanUpdate(same, false, readable)
	if _, checked := plan.Assignments["secret"]; !checked {
		t.Fatal("guessing the hidden value bypassed authorization")
	}
	clear := UpdateRecordPresetInput{Values: map[string]json.RawMessage{}}
	plan = current.PlanUpdate(clear, false, readable)
	if !plan.Changed || len(plan.Next.Values) != 1 || string(plan.Next.Values["secret"]) != "2" {
		t.Fatalf("hidden fields were replaced: %+v", plan)
	}
	if len(plan.Removals) != 1 || string(plan.Removals["public"]) != "1" {
		t.Fatalf("implicit field writes = %v", plan.Removals)
	}
	plan = current.PlanUpdate(clear, true, nil)
	if !plan.Changed || len(plan.Next.Values) != 0 || len(current.Values) != 2 {
		t.Fatalf("administrator replacement = %+v", plan)
	}
	patch := UpdateRecordPresetInput{Revision: 1, Values: make(map[string]json.RawMessage)}
	for i := range MaxRecordPresetFields {
		patch.Values[fmt.Sprintf("f%d", i)] = json.RawMessage("1")
	}
	if _, err := patch.Normalize(); err != nil {
		t.Fatal(err)
	}
	next := current.PlanUpdate(patch, false, readable).Next
	if _, err := next.EncodeValues(); !errs.HasCode(err, "invalid_fields") {
		t.Fatalf("81 merged fields = %v", err)
	}
	patch.Values["extra"] = json.RawMessage("1")
	if _, err := patch.Normalize(); !errs.HasCode(err, "invalid_fields") {
		t.Fatalf("81 supplied fields = %v", err)
	}
	raw, err := json.Marshal(strings.Repeat("x", MaxRecordPresetValuesBytes))
	if err != nil {
		t.Fatal(err)
	}
	next = current.PlanUpdate(UpdateRecordPresetInput{Values: map[string]json.RawMessage{"public": raw}}, false, readable).Next
	if _, err := next.EncodeValues(); !errs.HasCode(err, "invalid_fields") {
		t.Fatalf("oversized preset = %v", err)
	}
}

func TestRecordPresetApplyInitialValuesForFormConditions(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{
		ID: "story", CreateFormID: "create",
		FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "flag", DefaultValue: json.RawMessage("false")},
			{FieldID: "notes"},
		},
	}
	def := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{{ID: "flag", Kind: "boolean"}, {ID: "notes", Kind: "text"}},
		Types:  []configmodel.ProjectWorkItemType{kind},
		Forms: []configmodel.ProjectForm{{
			ID: "create", TypeID: "story", Context: "create",
			Fields: []configmodel.ProjectFormField{{
				FieldID:     "notes",
				VisibleWhen: &configmodel.ProjectFormCondition{FieldID: "flag", Equals: json.RawMessage("true")},
			}},
		}},
	}
	preset := RecordPreset{
		TypeID: "story", Title: "From Preset",
		Values: map[string]json.RawMessage{"notes": json.RawMessage(`"saved"`)},
	}
	cfg := RecordCopyContext{Kind: kind, Definition: def, Admin: true}
	applied, initial, err := preset.ApplyToWithInitial(CreateWorkItemInput{TypeID: "story"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RecordCreationValues(applied.Values, initial, def, kind)
	if err != nil || string(got["notes"]) != `"saved"` {
		t.Fatalf("untouched hidden preset value = %v, %v", got, err)
	}
	override, initial, err := preset.ApplyToWithInitial(CreateWorkItemInput{
		TypeID: "story", Values: map[string]json.RawMessage{"notes": json.RawMessage(`"changed"`)},
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordCreationValues(override.Values, initial, def, kind); !errs.HasCode(err, "form_field_hidden") {
		t.Fatalf("explicit override of hidden preset value = %v, want form_field_hidden", err)
	}
}
