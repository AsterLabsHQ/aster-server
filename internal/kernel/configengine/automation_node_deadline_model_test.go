package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/contracts/automationcontract"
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
	action := automationcontract.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name         string
		trigger      automationcontract.AutomationTrigger
		valid        bool
		invalidShape bool
	}{
		{"planned start for one node", automationcontract.AutomationTrigger{WorkflowID: workflowID, NodeID: nodeID}, true, false},
		{"planned due for all nodes", automationcontract.AutomationTrigger{WorkflowID: workflowID, Deadline: &automationcontract.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}, true, false},
		{"missing workflow", automationcontract.AutomationTrigger{NodeID: nodeID}, false, true},
		{"malformed node identifier", automationcontract.AutomationTrigger{WorkflowID: workflowID, NodeID: "not a node ID"}, false, true},
		{"unknown node", automationcontract.AutomationTrigger{WorkflowID: workflowID, NodeID: "missing"}, false, false},
		{"status workflow", automationcontract.AutomationTrigger{WorkflowID: "status-workflow"}, false, false},
		{"workflow not bound to type", automationcontract.AutomationTrigger{WorkflowID: "unbound-workflow", NodeID: nodeID}, false, false},
		{"incompatible field", automationcontract.AutomationTrigger{WorkflowID: workflowID, FieldID: "marker"}, false, true},
		{"incompatible status", automationcontract.AutomationTrigger{WorkflowID: workflowID, StatusID: "done"}, false, true},
		{"record dates exclude workflow selector", automationcontract.AutomationTrigger{WorkflowID: workflowID, Deadline: &automationcontract.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate, LocalTime: "09:00", TimeZone: "UTC"}}, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDeadlineEventType, typeID
			if trigger.Deadline == nil {
				trigger.Deadline = &automationcontract.AutomationDeadline{Source: AutomationDeadlineNodePlannedStart, LocalTime: "09:00", TimeZone: "UTC"}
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
	trigger := automationcontract.AutomationTrigger{EventType: AutomationDeadlineEventType, TypeID: typeID, WorkflowID: "older-workflow", NodeID: "review",
		Deadline: &automationcontract.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}
	action := automationcontract.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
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
