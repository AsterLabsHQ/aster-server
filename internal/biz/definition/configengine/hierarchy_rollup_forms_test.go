package configengine

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNormalizeProjectFormConditions(t *testing.T) {
	condition := func(id, value string) *ProjectFormCondition {
		return &ProjectFormCondition{FieldID: id, Equals: json.RawMessage(value)}
	}
	form := ProjectForm{Context: "create", Fields: []ProjectFormField{{
		FieldID:      "notes",
		RequiredWhen: condition("approved", " true "),
		VisibleWhen:  condition("approved", " false "),
		ReadOnlyWhen: condition("priority", `"\u0075rgent"`),
	}, {FieldID: "priority"}}}
	if err := NormalizeProjectFormOptions(&form); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(form.Fields)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"fieldId":"notes","requiredWhen":{"fieldId":"approved","equals":true},"visibleWhen":{"fieldId":"approved","equals":false},"readOnlyWhen":{"fieldId":"priority","equals":"urgent"}},{"fieldId":"priority"}]`
	if string(raw) != want {
		t.Fatalf("normalized fields = %s, want %s", raw, want)
	}
	for _, tt := range []struct {
		name, context string
		visible, lock *ProjectFormCondition
	}{
		{"transition visibility", "transition", condition("approved", "true"), nil},
		{"transition lock", "transition", nil, condition("approved", "true")},
		{"self visibility", "detail", condition("notes", "true"), nil},
		{"self lock", "create", nil, condition("notes", "true")},
		{"null", "create", condition("approved", "null"), nil},
		{"missing value", "detail", nil, condition("approved", "")},
		{"number", "create", nil, condition("approved", "1")},
		{"invalid option", "detail", condition("priority", `"not an id"`), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			form := ProjectForm{Context: tt.context, Fields: []ProjectFormField{{
				FieldID: "notes", VisibleWhen: tt.visible, ReadOnlyWhen: tt.lock,
			}}}
			if err := NormalizeProjectFormOptions(&form); !errs.HasCode(err, "invalid_project_form_condition") {
				t.Fatalf("condition error = %v", err)
			}
		})
	}
}

func TestCreateFormRuntimeVisibilityRequiredBinding(t *testing.T) {
	kind := ProjectWorkItemType{
		ID: "task", CreateFormID: "create",
		FieldBindings: []ProjectFieldBinding{{FieldID: "flag"}, {FieldID: "notes", Required: true}},
	}
	config := ProjectDefinition{
		Fields: []ProjectField{{ID: "flag", Kind: "boolean"}, {ID: "notes", Kind: "text"}},
		Types:  []ProjectWorkItemType{kind},
		Forms: []ProjectForm{{
			ID: "create", TypeID: "task", Context: "create",
			Fields: []ProjectFormField{{
				FieldID:     "notes",
				VisibleWhen: &ProjectFormCondition{FieldID: "flag", Equals: json.RawMessage("true")},
			}},
		}},
	}
	if err := validateCreateFormFieldsWithInputs(config, kind, map[string]json.RawMessage{}, nil); err != nil {
		t.Fatalf("static hidden binding failed: %v", err)
	}
	if err := validateCreateFormFieldsWithInputs(config, kind, map[string]json.RawMessage{}, []string{"flag"}); !errs.HasCode(err, "create_form_required_field") {
		t.Fatalf("runtime-revealed binding error = %v, want create_form_required_field", err)
	}
	if err := validateCreateFormFieldsWithInputs(config, kind, map[string]json.RawMessage{}, []string{"flag", "notes"}); err != nil {
		t.Fatalf("provided runtime input failed: %v", err)
	}
}
