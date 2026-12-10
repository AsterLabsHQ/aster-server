package store

import (
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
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
	action := AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name         string
		trigger      AutomationTrigger
		valid        bool
		invalidShape bool
	}{
		{"planned start for one node", AutomationTrigger{WorkflowID: workflowID, NodeID: nodeID}, true, false},
		{"planned due for all nodes", AutomationTrigger{WorkflowID: workflowID, Deadline: &AutomationDeadline{Source: automationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}, true, false},
		{"missing workflow", AutomationTrigger{NodeID: nodeID}, false, true},
		{"malformed node identifier", AutomationTrigger{WorkflowID: workflowID, NodeID: "not a node ID"}, false, true},
		{"unknown node", AutomationTrigger{WorkflowID: workflowID, NodeID: "missing"}, false, false},
		{"status workflow", AutomationTrigger{WorkflowID: "status-workflow"}, false, false},
		{"workflow not bound to type", AutomationTrigger{WorkflowID: "unbound-workflow", NodeID: nodeID}, false, false},
		{"incompatible field", AutomationTrigger{WorkflowID: workflowID, FieldID: "marker"}, false, true},
		{"incompatible status", AutomationTrigger{WorkflowID: workflowID, StatusID: "done"}, false, true},
		{"record dates exclude workflow selector", AutomationTrigger{WorkflowID: workflowID, Deadline: &AutomationDeadline{Source: automationDeadlinePlannedDueDate, LocalTime: "09:00", TimeZone: "UTC"}}, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = automationDeadlineEventType, typeID
			if trigger.Deadline == nil {
				trigger.Deadline = &AutomationDeadline{Source: automationDeadlineNodePlannedStart, LocalTime: "09:00", TimeZone: "UTC"}
			}
			err := configengine.ValidateAutomationTriggerShape(trigger, nil, action)
			if (err != nil) != test.invalidShape {
				t.Fatalf("unexpected trigger shape result: %v", err)
			}
			if err == nil {
				err = configengine.ValidateAutomationReferences(kinds, definition, trigger, nil, action)
			}
			if test.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != "invalid_automation_definition" {
					t.Fatalf("expected invalid_automation_definition, got %v", err)
				}
			}
		})
	}
}

func TestAutomationNodeDeadlineExecutionPreservesCurrentFieldAccess(t *testing.T) {
	const typeID = "work-item"
	trigger := AutomationTrigger{EventType: automationDeadlineEventType, TypeID: typeID, WorkflowID: "older-workflow", NodeID: "review",
		Deadline: &AutomationDeadline{Source: automationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}
	action := AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	kind := Type{ID: typeID, Fields: []Field{{ID: "marker", Kind: "text"}}}
	kinds := map[string]Type{typeID: kind}
	if err := configengine.ValidateAutomationReferences(kinds, nil, trigger, nil, action); err == nil {
		t.Fatal("an author must select a node workflow in the current definitions")
	}
	if err := configengine.ValidateAutomationReferencesWithWorkflowCheck(kinds, nil, trigger, nil, action, false); err != nil {
		t.Fatalf("current workflow definitions rejected an already matched pinned node: %v", err)
	}
	kind.Fields[0].WriteGroupIDs = []string{"restricted"}
	if err := configengine.ValidateAutomationReferencesWithWorkflowCheck(kinds, nil, trigger, nil, action, false); err == nil {
		t.Fatal("pinned node execution bypassed a current action field restriction")
	}
}
