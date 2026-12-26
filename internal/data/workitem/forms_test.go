package workitem

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestProjectRecordFormConditions(t *testing.T) {
	configured := configmodel.ProjectFormField{
		FieldID:      "notes",
		RequiredWhen: &configmodel.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"high"`)},
		VisibleWhen:  &configmodel.ProjectFormCondition{FieldID: "closed", Equals: json.RawMessage("false")},
		ReadOnlyWhen: &configmodel.ProjectFormCondition{FieldID: "stage", Equals: json.RawMessage(`"review"`)},
	}
	values := map[string]json.RawMessage{
		"closed": json.RawMessage("false"), "stage": json.RawMessage(`"review"`), "other": json.RawMessage("true"),
	}
	var field RecordFormField
	projected := map[string]json.RawMessage{}
	projectRecordFormConditions(&field, configured, nil, values, projected)
	if field.RequiredWhen != configured.RequiredWhen || field.VisibleWhen != configured.VisibleWhen || field.ReadOnlyWhen != configured.ReadOnlyWhen ||
		len(projected) != 2 || string(projected["closed"]) != "false" || string(projected["stage"]) != `"review"` {
		t.Fatalf("form rules and initial values: %+v, %v", field, projected)
	}
	if field.ReadOnly || field.Writable(projected) {
		t.Fatal("a conditional lock must be reevaluated independently of write permission")
	}
	raw, err := json.Marshal(field)
	if err != nil || !bytes.Contains(raw, []byte(`"visibleWhen":{"fieldId":"closed","equals":false}`)) ||
		!bytes.Contains(raw, []byte(`"readOnlyWhen":{"fieldId":"stage","equals":"review"}`)) {
		t.Fatalf("projected form JSON: %s, %v", raw, err)
	}
	projected = map[string]json.RawMessage{}
	projectRecordFormConditions(&field, configured, map[string]bool{"priority": true}, values, projected)
	if field.RequiredWhen == nil || field.VisibleWhen != nil || field.ReadOnlyWhen != nil || len(projected) != 0 {
		t.Fatalf("unreadable conditions or values escaped the projection: %+v, %v", field, projected)
	}
	raw, err = json.Marshal(field)
	if err != nil || bytes.Contains(raw, []byte("visibleWhen")) || bytes.Contains(raw, []byte("readOnlyWhen")) {
		t.Fatalf("unexpected optional rule in JSON: %s, %v", raw, err)
	}
}
