package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestAutomationNodeDeadlineDefinition(t *testing.T) {
	const (
		typeID     = "work-item"
		workflowID = "node-workflow"
		nodeID     = "review"
	)
	kinds := map[string]Type{typeID: {ID: typeID, Fields: []Field{{ID: "marker", Kind: "text"}}}}
	definition := &ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: typeID, WorkflowIDs: []string{workflowID, "status-workflow"}}},
		Workflows: []ProjectWorkflow{
			{ID: workflowID, NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: nodeID}}}},
			{ID: "status-workflow"},
			{ID: "unbound-workflow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: nodeID}}}},
		},
	}
	actions := []AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}}
	for _, test := range []struct {
		name         string
		trigger      automationmodel.AutomationTrigger
		valid        bool
		invalidShape bool
	}{
		{"planned start for one node", automationmodel.AutomationTrigger{WorkflowID: workflowID, NodeIDs: []string{nodeID}}, true, false},
		{"planned due for all nodes", automationmodel.AutomationTrigger{WorkflowID: workflowID, Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}, true, false},
		{"missing workflow", automationmodel.AutomationTrigger{NodeIDs: []string{nodeID}}, false, true},
		{"malformed node identifier", automationmodel.AutomationTrigger{WorkflowID: workflowID, NodeIDs: []string{"not a node ID"}}, false, true},
		{"unknown node", automationmodel.AutomationTrigger{WorkflowID: workflowID, NodeIDs: []string{"missing"}}, false, false},
		{"status workflow", automationmodel.AutomationTrigger{WorkflowID: "status-workflow"}, false, false},
		{"workflow not bound to type", automationmodel.AutomationTrigger{WorkflowID: "unbound-workflow", NodeIDs: []string{nodeID}}, false, false},
		{"incompatible field", automationmodel.AutomationTrigger{WorkflowID: workflowID, FieldID: "marker"}, false, true},
		{"incompatible status", automationmodel.AutomationTrigger{WorkflowID: workflowID, StatusID: "done"}, false, true},
		{"record dates exclude workflow selector", automationmodel.AutomationTrigger{WorkflowID: workflowID, Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate, LocalTime: "09:00", TimeZone: "UTC"}}, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDeadlineEventType, typeID
			if trigger.Deadline == nil {
				trigger.Deadline = &automationmodel.AutomationDeadline{Source: AutomationDeadlineNodePlannedStart, LocalTime: "09:00", TimeZone: "UTC"}
			}
			err := ValidateAutomationRuleShape(trigger, "all", nil, actions)
			if (err != nil) != test.invalidShape {
				t.Fatalf("unexpected trigger shape result: %v", err)
			}
			if err == nil {
				err = ValidateAutomationRuleReferences(kinds, definition, trigger, "all", nil, actions)
			}
			if test.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var domain *errs.Error
				if !errors.As(err, &domain) || domain.Code != "invalid_automation_definition" {
					t.Fatalf("expected invalid_automation_definition, got %v", err)
				}
			}
		})
	}
}

func TestAutomationNodeDeadlineExecutionPreservesCurrentFieldAccess(t *testing.T) {
	const typeID = "work-item"
	trigger := automationmodel.AutomationTrigger{EventType: AutomationDeadlineEventType, TypeID: typeID, WorkflowID: "older-workflow", NodeIDs: []string{"review"},
		Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}
	actions := []AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}}
	kind := Type{ID: typeID, Fields: []Field{{ID: "marker", Kind: "text"}}}
	kinds := map[string]Type{typeID: kind}
	if err := ValidateAutomationRuleReferences(kinds, nil, trigger, "all", nil, actions); err == nil {
		t.Fatal("an author must select a node workflow in the current definitions")
	}
	if err := ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, nil, trigger, "all", nil, actions, false); err != nil {
		t.Fatalf("current workflow definitions rejected an already matched pinned node: %v", err)
	}
	kind.Fields[0].WriteGroupIDs = []string{"restricted"}
	if err := ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, nil, trigger, "all", nil, actions, false); err == nil {
		t.Fatal("pinned node execution bypassed a current action field restriction")
	}
}
