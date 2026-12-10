package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/platform/errs"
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
	action := automationkit.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name         string
		trigger      automationkit.AutomationTrigger
		valid        bool
		invalidShape bool
	}{
		{"planned start for one node", automationkit.AutomationTrigger{WorkflowID: workflowID, NodeID: nodeID}, true, false},
		{"planned due for all nodes", automationkit.AutomationTrigger{WorkflowID: workflowID, Deadline: &automationkit.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}, true, false},
		{"missing workflow", automationkit.AutomationTrigger{NodeID: nodeID}, false, true},
		{"malformed node identifier", automationkit.AutomationTrigger{WorkflowID: workflowID, NodeID: "not a node ID"}, false, true},
		{"unknown node", automationkit.AutomationTrigger{WorkflowID: workflowID, NodeID: "missing"}, false, false},
		{"status workflow", automationkit.AutomationTrigger{WorkflowID: "status-workflow"}, false, false},
		{"workflow not bound to type", automationkit.AutomationTrigger{WorkflowID: "unbound-workflow", NodeID: nodeID}, false, false},
		{"incompatible field", automationkit.AutomationTrigger{WorkflowID: workflowID, FieldID: "marker"}, false, true},
		{"incompatible status", automationkit.AutomationTrigger{WorkflowID: workflowID, StatusID: "done"}, false, true},
		{"record dates exclude workflow selector", automationkit.AutomationTrigger{WorkflowID: workflowID, Deadline: &automationkit.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate, LocalTime: "09:00", TimeZone: "UTC"}}, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDeadlineEventType, typeID
			if trigger.Deadline == nil {
				trigger.Deadline = &automationkit.AutomationDeadline{Source: AutomationDeadlineNodePlannedStart, LocalTime: "09:00", TimeZone: "UTC"}
			}
			err := ValidateAutomationTriggerShape(trigger, nil, action)
			if (err != nil) != test.invalidShape {
				t.Fatalf("unexpected trigger shape result: %v", err)
			}
			if err == nil {
				err = ValidateAutomationReferences(kinds, definition, trigger, nil, action)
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
	trigger := automationkit.AutomationTrigger{EventType: AutomationDeadlineEventType, TypeID: typeID, WorkflowID: "older-workflow", NodeID: "review",
		Deadline: &automationkit.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}
	action := automationkit.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	kind := Type{ID: typeID, Fields: []Field{{ID: "marker", Kind: "text"}}}
	kinds := map[string]Type{typeID: kind}
	if err := ValidateAutomationReferences(kinds, nil, trigger, nil, action); err == nil {
		t.Fatal("an author must select a node workflow in the current definitions")
	}
	if err := ValidateAutomationReferencesWithWorkflowCheck(kinds, nil, trigger, nil, action, false); err != nil {
		t.Fatalf("current workflow definitions rejected an already matched pinned node: %v", err)
	}
	kind.Fields[0].WriteGroupIDs = []string{"restricted"}
	if err := ValidateAutomationReferencesWithWorkflowCheck(kinds, nil, trigger, nil, action, false); err == nil {
		t.Fatal("pinned node execution bypassed a current action field restriction")
	}
}
