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
