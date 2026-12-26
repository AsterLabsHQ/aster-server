package model

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestProjectedFormFieldWritable(t *testing.T) {
	field := RecordFormField{
		VisibleWhen:  &configmodel.ProjectFormCondition{FieldID: "closed", Equals: json.RawMessage("false")},
		ReadOnlyWhen: &configmodel.ProjectFormCondition{FieldID: "stage", Equals: json.RawMessage(`"review"`)},
	}
	values := map[string]json.RawMessage{}
	if field.Writable(values) {
		t.Fatal("an absent flag matched false")
	}
	values["closed"] = json.RawMessage("false")
	if !field.Writable(values) {
		t.Fatal("a visible field without a matching lock should be editable")
	}
	values["stage"] = json.RawMessage(`"review"`)
	if field.Writable(values) {
		t.Fatal("matching lock was ignored")
	}
	field.ReadOnly = true
	values["stage"] = json.RawMessage(`"open"`)
	if field.Writable(values) {
		t.Fatal("changing a controller granted write permission")
	}
}
