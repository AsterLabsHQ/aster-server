package model

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestCreationWorkflowUsesEffectiveValues(t *testing.T) {
	kind := configmodel.ProjectWorkItemType{
		DefaultWorkflowID: "default",
		WorkflowSelectionRules: []configmodel.WorkflowSelectionRule{
			{WorkflowID: "ignored"},
			{WorkflowID: "review", BusinessLineKey: "delivery", Conditions: []configmodel.ProjectFormCondition{{FieldID: "check", Equals: json.RawMessage("true")}}},
			{WorkflowID: "fast", BusinessLineKey: "delivery"},
		},
	}
	for _, tc := range []struct{ explicit, line, value, want string }{
		{"manual", "delivery", "true", "manual"},
		{"", "delivery", "true", "review"},
		{"", "delivery", "null", "fast"},
		{"", "other", "true", "default"},
	} {
		values := map[string]json.RawMessage{"check": json.RawMessage(tc.value)}
		if got := SelectRecordCreationWorkflowForBusinessLine(kind, tc.explicit, values, tc.line); got != tc.want {
			t.Fatalf("workflow for %+v = %q", tc, got)
		}
	}
}
