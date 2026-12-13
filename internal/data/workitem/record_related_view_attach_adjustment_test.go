package workitem

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRelatedViewAdjustmentKeepsMatchingAmbiguousChoices(t *testing.T) {
	options := []configmodel.Option{{ID: "rush-one", Label: "加急"}, {ID: "rush-two", Label: "加急"}, {ID: "regular", Label: "常规"}}
	fields := []configmodel.Field{
		{ID: "priority-id", Key: "priority", Kind: "select", Options: options},
		{ID: "lanes-id", Key: "lanes", Kind: "multi_select", Options: options},
		{ID: "ready-id", Key: "ready", Name: "已就绪", Kind: "boolean"},
	}
	leaves := []relatedViewAdjustmentLeaf{
		{field: "priority", kind: "select", operator: "eq", value: json.RawMessage(`"加急"`)},
		{field: "lanes", kind: "multi_select", operator: "contains", value: json.RawMessage(`"加急"`)},
		{field: "lanes", kind: "multi_select", operator: "eq", value: json.RawMessage(`["加急","加急"]`)},
		{field: "ready", kind: "boolean", operator: "eq", value: json.RawMessage(`true`)},
	}
	values := map[string]json.RawMessage{"priority-id": json.RawMessage(`"rush-one"`),
		"lanes-id": json.RawMessage(`["rush-one","rush-two"]`), "ready-id": json.RawMessage(`false`)}
	changes, err := relatedViewAdjustmentChanges(fields, values, nil, leaves, true)
	if err != nil || len(changes) != 1 || changes[0].FieldID != "ready-id" || string(changes[0].Before) != "false" || string(changes[0].After) != "true" {
		t.Fatalf("already satisfied option labels should not require resolving a new ID: %+v, %v", changes, err)
	}
	values["priority-id"] = json.RawMessage(`"regular"`)
	_, err = relatedViewAdjustmentChanges(fields, values, nil, leaves, true)
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != "related_view_adjustment_unsupported" {
		t.Fatalf("ambiguous choice assignment must be rejected: %v", err)
	}
}
