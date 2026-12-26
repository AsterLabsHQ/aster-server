package model

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRecordCreationFormConditions(t *testing.T) {
	type values = map[string]json.RawMessage
	off, on := json.RawMessage("false"), json.RawMessage("true")
	high := json.RawMessage(`"high"`)
	note := json.RawMessage(`"note"`)
	kind := configmodel.ProjectWorkItemType{CreateFormID: "create", FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "enabled", DefaultValue: off}, {FieldID: "priority"}, {FieldID: "note", Required: true},
	}}
	config := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "enabled", Kind: "boolean"}, {ID: "priority", Kind: "select", Options: []configmodel.Option{{ID: "high"}}},
			{ID: "note", Kind: "text"},
		},
		Forms: []configmodel.ProjectForm{{ID: "create", Fields: []configmodel.ProjectFormField{{
			FieldID:      "note",
			VisibleWhen:  &configmodel.ProjectFormCondition{FieldID: "enabled", Equals: on},
			ReadOnlyWhen: &configmodel.ProjectFormCondition{FieldID: "priority", Equals: high},
		}}}},
	}
	for _, tc := range []struct {
		name          string
		sent, initial values
		code          string
	}{
		{"hidden by default", nil, nil, ""},
		{"hidden clear of absent", values{"note": json.RawMessage("null")}, nil, ""},
		{"hidden beats lock", values{"note": note, "priority": high}, nil, "form_field_hidden"},
		{"revealed binding", values{"enabled": on}, nil, "required_field"},
		{"reveal and fill", values{"enabled": on, "note": note}, nil, ""},
		{"lock and fill", values{"enabled": on, "priority": high, "note": note}, nil, "form_field_read_only"},
		{"generated", values{"note": note}, values{"note": note}, ""},
		{"override generated", values{"note": note}, values{"note": json.RawMessage(`"old"`)}, "form_field_hidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RecordCreationValues(tc.sent, tc.initial, config, kind)
			if tc.code == "" {
				if err != nil || got["enabled"] == nil || (string(tc.sent["note"]) == string(note) && string(got["note"]) != string(note)) {
					t.Fatalf("creation result %s, %v", got, err)
				}
				return
			}
			var issue FieldIssue
			if !errs.HasCode(err, tc.code) || !errors.As(err, &issue) || len(issue.IDs) != 1 || issue.IDs[0] != "note" {
				t.Fatalf("expected %s on note, got %v, %+v", tc.code, err, issue)
			}
		})
	}
	kind.FieldBindings[2].DefaultValue = note
	got, err := RecordCreationValues(values{"note": json.RawMessage(`"\u006eote"`)}, nil, config, kind)
	if err != nil || got["note"] == nil {
		t.Fatalf("echo of hidden default: %s, %v", got, err)
	}
	if _, err := RecordCreationValues(values{"note": json.RawMessage("null")}, nil, config, kind); !errs.HasCode(err, "form_field_hidden") {
		t.Fatalf("clearing the default: %v", err)
	}
}

func TestRecordDetailFormConditions(t *testing.T) {
	type values = map[string]json.RawMessage
	on, off := json.RawMessage("true"), json.RawMessage("false")
	flag := &configmodel.ProjectFormCondition{FieldID: "show", Equals: on}
	lock := &configmodel.ProjectFormCondition{FieldID: "done", Equals: off}
	form := &configmodel.ProjectForm{Fields: []configmodel.ProjectFormField{{
		FieldID: "amount", Required: true, RequiredWhen: lock, VisibleWhen: flag, ReadOnlyWhen: lock,
	}}}
	fields := map[string]configmodel.Field{
		"amount": {ID: "amount", Kind: "number"}, "show": {ID: "show", Kind: "boolean"}, "done": {ID: "done", Kind: "boolean"},
	}
	pinned := &configmodel.RecordTransitionForm{Fields: []configmodel.Field{
		{ID: "amount", Kind: "number", Required: true}, fields["done"], fields["show"],
	}}
	before := values{"amount": json.RawMessage("1.00"), "show": on}
	edit := values{"done": off}
	merged := RecordFormEditValues(fields, pinned, before, nil, edit)
	if err := ValidateRecordFormWrites(form, before, merged, values{"amount": json.RawMessage("1e0")}); err != nil {
		t.Fatalf("numeric echo: %v", err)
	}
	if err := ValidateRecordFormWrites(form, before, merged, values{"amount": json.RawMessage("null")}); !errs.HasCode(err, "form_field_read_only") {
		t.Fatalf("transition lock: %v", err)
	}
	unlocked := RecordFormEditValues(fields, pinned, merged, values{"done": on}, nil)
	if err := ValidateRecordFormWrites(form, merged, unlocked, values{"amount": json.RawMessage("2")}); err != nil {
		t.Fatalf("unlock and change: %v", err)
	}
	hidden := RecordFormEditValues(fields, pinned, merged, values{"show": off}, nil)
	if RecordFormFieldRequired(form.Fields[0], hidden) || string(hidden["amount"]) != "1.00" || string(before["show"]) != "true" {
		t.Fatalf("hidden value or original changed: %s, %s", hidden, before)
	}
	effective := VisibleTransitionRequirements(pinned, HiddenRecordFormFields(form, hidden))
	if effective.Fields[0].Required || !pinned.Fields[0].Required {
		t.Fatal("hiding a field changed a shared workflow snapshot")
	}
	delete(hidden, "amount")
	if err := ValidateDetailFormEdit(form, fields, before, hidden, values{"show": off}, nil); err != nil {
		t.Fatalf("hidden required field: %v", err)
	}
	reveal := values{"show": on}
	if err := ValidateDetailFormEdit(form, fields, hidden, reveal, nil, reveal); !errs.HasCode(err, "detail_form_required_field") {
		t.Fatalf("transition revealing required field: %v", err)
	}
	if err := ValidateDetailFormEdit(form, fields, reveal, reveal, values{"show": on}, nil); err != nil {
		t.Fatalf("unchanged controller: %v", err)
	}
	multi := &configmodel.ProjectForm{Fields: []configmodel.ProjectFormField{
		{FieldID: "a", VisibleWhen: flag},
		{FieldID: "b", VisibleWhen: flag},
		{FieldID: "c", ReadOnlyWhen: lock},
	}}
	err := ValidateRecordFormWrites(multi, values{}, values{"show": off, "done": off}, values{
		"a": json.RawMessage(`"x"`), "b": json.RawMessage(`"y"`), "c": json.RawMessage(`"z"`),
	})
	var issue FieldIssue
	if !errs.HasCode(err, "form_field_hidden") || !errors.As(err, &issue) || len(issue.IDs) != 2 || issue.IDs[0] != "a" || issue.IDs[1] != "b" {
		t.Fatalf("multi hidden field issue = %v, %+v", err, issue)
	}
	if err := ValidateRecordFormFieldWrite(multi.Fields[2], nil, json.RawMessage(`"z"`), values{"done": off}); !errs.HasCode(err, "form_field_read_only") {
		t.Fatalf("single locked cell = %v", err)
	}
}

func TestApplyRecordBindingDefaults(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "mapped", DefaultValue: json.RawMessage(`"default"`)},
		{FieldID: "cleared", DefaultValue: json.RawMessage(`"default"`)},
		{FieldID: "empty", DefaultValue: json.RawMessage(`null`)},
		{FieldID: "missing", DefaultValue: json.RawMessage(`false`)},
	}}
	result := map[string]json.RawMessage{"mapped": json.RawMessage(`"value"`)}
	ApplyRecordBindingDefaults(result, map[string]json.RawMessage{"cleared": json.RawMessage(`null`)}, kind)
	if len(result) != 2 || string(result["mapped"]) != `"value"` || string(result["missing"]) != "false" {
		t.Fatalf("unexpected defaults: %s", result)
	}
}

func TestOptionDisabledAndParentValidationInFieldValues(t *testing.T) {
	options := []configmodel.Option{
		{ID: "root", Label: "根"},
		{ID: "ok_a", Label: "可用A", ParentID: "root"},
		{ID: "ok_b", Label: "可用B", ParentID: "root"},
		{ID: "off_leaf", Label: "停用叶子", ParentID: "root", Disabled: true},
		{ID: "off_branch", Label: "停用分支", Disabled: true},
		{ID: "off_desc", Label: "停用后代", ParentID: "off_branch"},
		{ID: "parent_only_disabled_child", Label: "仅停用子项的父项"},
		{ID: "disabled_only_child", Label: "唯一停用子项", ParentID: "parent_only_disabled_child", Disabled: true},
	}

	requireOptionErr := func(t *testing.T, err error, code, fieldName string) {
		t.Helper()
		var domainErr *errs.Error
		if err == nil || !errs.HasCode(err, code) {
			t.Fatalf("expected error %s, got %v", code, err)
		}
		if e, ok := err.(*errs.Error); ok {
			domainErr = e
		}
		if domainErr == nil || domainErr.Status != http.StatusBadRequest || !strings.Contains(domainErr.Message, fieldName) {
			t.Fatalf("expected 400 %s mentioning %q, got %+v", code, fieldName, domainErr)
		}
	}

	// 1. Single choice (select): kept, added, removed, ancestor disabled, parent with enabled/disabled children.
	single := configmodel.Field{ID: "cat", Name: "业务分类", Kind: "select", Options: options}
	requireOptionErr(t, ValidateRecordFieldValueChange(single, nil, json.RawMessage(`"off_leaf"`)), "field_option_disabled", "业务分类")
	requireOptionErr(t, ValidateRecordFieldValueChange(single, json.RawMessage(`"ok_a"`), json.RawMessage(`"off_desc"`)), "field_option_disabled", "业务分类")
	requireOptionErr(t, ValidateRecordFieldValueChange(single, nil, json.RawMessage(`"root"`)), "field_option_has_children", "业务分类")
	requireOptionErr(t, ValidateRecordFieldValueChange(single, nil, json.RawMessage(`"parent_only_disabled_child"`)), "field_option_has_children", "业务分类")
	// Keeping already-held disabled, ancestor-disabled, or parent value stays valid.
	for _, kept := range []string{`"off_leaf"`, `"off_desc"`, `"root"`} {
		if err := ValidateRecordFieldValueChange(single, json.RawMessage(kept), json.RawMessage(kept)); err != nil {
			t.Fatalf("kept single option %s rejected: %v", kept, err)
		}
	}
	// Removing / replacing disabled option with an enabled leaf or null succeeds.
	if err := ValidateRecordFieldValueChange(single, json.RawMessage(`"off_leaf"`), json.RawMessage(`"ok_a"`)); err != nil {
		t.Fatalf("replacing disabled single option rejected: %v", err)
	}
	if err := ValidateRecordFieldValueChange(single, json.RawMessage(`"off_leaf"`), json.RawMessage(`null`)); err != nil {
		t.Fatalf("clearing disabled single option rejected: %v", err)
	}

	// 2. Multiple choice (multi_select): kept while editing siblings, added, removed, parent.
	multi := configmodel.Field{ID: "tags", Name: "多选分类", Kind: "multi_select", Options: options}
	// Keeping disabled option while adding/removing other enabled options stays valid.
	if err := ValidateRecordFieldValueChange(multi, json.RawMessage(`["off_leaf","ok_a"]`), json.RawMessage(`["off_leaf","ok_b"]`)); err != nil {
		t.Fatalf("kept multi option while changing sibling rejected: %v", err)
	}
	// Removing disabled option succeeds.
	if err := ValidateRecordFieldValueChange(multi, json.RawMessage(`["off_leaf","ok_a"]`), json.RawMessage(`["ok_a"]`)); err != nil {
		t.Fatalf("removing disabled multi option rejected: %v", err)
	}
	// Duplicate option IDs in multi_select are rejected even when already held.
	if err := ValidateRecordFieldValueChange(multi, json.RawMessage(`["off_leaf"]`), json.RawMessage(`["off_leaf","off_leaf"]`)); !errs.HasCode(err, "invalid_field_value") {
		t.Fatalf("duplicate multi_select option error = %v, want invalid_field_value", err)
	}
	// Newly adding disabled option or parent fails.
	requireOptionErr(t, ValidateRecordFieldValueChange(multi, json.RawMessage(`["ok_a"]`), json.RawMessage(`["ok_a","off_leaf"]`)), "field_option_disabled", "多选分类")
	requireOptionErr(t, ValidateRecordFieldValueChange(multi, json.RawMessage(`["ok_a"]`), json.RawMessage(`["ok_a","root"]`)), "field_option_has_children", "多选分类")

	// 3. Compound field with select + multi_select children.
	compound := configmodel.Field{
		ID: "items", Name: "交付清单", Kind: CompoundFieldKind,
		Children: []configmodel.CompoundFieldChild{
			{ID: "kind", Name: "类型", Kind: "select", Options: options},
			{ID: "labels", Name: "标记", Kind: "multi_select", Options: options},
			{ID: "note", Name: "说明", Kind: "text"},
		},
	}
	prevRows := json.RawMessage(`[{"kind":"off_leaf","labels":["off_desc","ok_a"],"note":"v1"}]`)
	// Keeping the disabled options while changing text and swapping enabled sibling stays valid.
	keptRows := json.RawMessage(`[{"kind":"off_leaf","labels":["off_desc","ok_b"],"note":"v2"},{"kind":"ok_a"}]`)
	if err := ValidateRecordFieldValueChange(compound, prevRows, keptRows); err != nil {
		t.Fatalf("kept compound disabled options rejected: %v", err)
	}
	// Reordering compound rows while keeping the same disabled options stays valid.
	reorderedRows := json.RawMessage(`[{"kind":"ok_a"},{"kind":"off_leaf","labels":["off_desc","ok_b"],"note":"v3"}]`)
	if err := ValidateRecordFieldValueChange(compound, keptRows, reorderedRows); err != nil {
		t.Fatalf("reordered compound rows rejected: %v", err)
	}
	// Removing disabled options from compound rows succeeds.
	removedRows := json.RawMessage(`[{"kind":"ok_a","labels":["ok_a"],"note":"v2"}]`)
	if err := ValidateRecordFieldValueChange(compound, prevRows, removedRows); err != nil {
		t.Fatalf("removing compound disabled options rejected: %v", err)
	}
	// Adding a second occurrence of a disabled option in a new row is refused.
	addedDisabledRow := json.RawMessage(`[{"kind":"off_leaf","labels":["ok_a"]},{"kind":"off_leaf"}]`)
	requireOptionErr(t, ValidateRecordFieldValueChange(compound, prevRows, addedDisabledRow), "field_option_disabled", "交付清单")
	// Adding a parent option in a compound child is refused.
	addedParentRow := json.RawMessage(`[{"kind":"root"}]`)
	requireOptionErr(t, ValidateRecordFieldValueChange(compound, nil, addedParentRow), "field_option_has_children", "交付清单")

	// 4. Transition / node form submission checks both pinned and live field options.
	pinnedField := configmodel.Field{
		ID: "cat", Name: "业务分类", Kind: "select",
		Options: []configmodel.Option{{ID: "ok_a", Label: "可用A"}, {ID: "off_leaf", Label: "旧可用"}},
	}
	liveField := single
	form := &configmodel.RecordTransitionForm{ID: "f1", Name: "完成表单", Fields: []configmodel.Field{pinnedField}}
	_, err := ApplyRecordTransitionForm(
		map[string]json.RawMessage{"cat": json.RawMessage(`"ok_a"`)},
		map[string]configmodel.Field{"cat": liveField},
		map[string]json.RawMessage{"cat": json.RawMessage(`"off_leaf"`)},
		form,
		nil,
	)
	requireOptionErr(t, err, "field_option_disabled", "业务分类")
}
