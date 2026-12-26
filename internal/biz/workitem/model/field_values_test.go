package model

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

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
