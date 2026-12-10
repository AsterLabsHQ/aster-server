package store

import (
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configengine"
)

func TestAutomationDwellDefinition(t *testing.T) {
	const typeID = "issue"
	statuses := []WorkflowStatus{{ID: "review", Category: "in_progress"}, {ID: "closed", Category: "done"}}
	kinds := map[string]Type{typeID: {ID: typeID, Workflow: defaultWorkflow(), Fields: []Field{{ID: "marker", Kind: "text"}}}}
	definition := &ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: typeID, WorkflowIDs: []string{"status-flow", "node-flow"}}},
		Workflows: []ProjectWorkflow{
			{ID: "status-flow", Statuses: statuses},
			{ID: "node-flow", Statuses: statuses, NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "build"}}}},
		},
	}
	action := AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name    string
		trigger AutomationTrigger
		source  string
		minutes int
		legacy  bool
		valid   bool
	}{
		{"authored status in any bound workflow", AutomationTrigger{StatusID: "review"}, automationDwellStatus, 1, false, true},
		{"specific authored status workflow", AutomationTrigger{StatusID: "review", WorkflowID: "status-flow"}, automationDwellStatus, 525600, false, true},
		{"legacy status", AutomationTrigger{StatusID: "todo"}, automationDwellStatus, 90, true, true},
		{"specific node", AutomationTrigger{WorkflowID: "node-flow", NodeID: "build"}, automationDwellNode, 30, false, true},
		{"any node", AutomationTrigger{WorkflowID: "node-flow"}, automationDwellNode, 30, false, true},
		{"authored terminal status", AutomationTrigger{StatusID: "closed"}, automationDwellStatus, 90, false, false},
		{"legacy terminal status", AutomationTrigger{StatusID: "done"}, automationDwellStatus, 90, true, false},
		{"legacy workflow selector", AutomationTrigger{StatusID: "todo", WorkflowID: "status-flow"}, automationDwellStatus, 90, true, false},
		{"node workflow status", AutomationTrigger{StatusID: "review", WorkflowID: "node-flow"}, automationDwellStatus, 90, false, false},
		{"node from another workflow", AutomationTrigger{WorkflowID: "status-flow", NodeID: "build"}, automationDwellNode, 30, false, false},
		{"missing status", AutomationTrigger{}, automationDwellStatus, 60, false, false},
		{"missing node workflow", AutomationTrigger{NodeID: "build"}, automationDwellNode, 60, false, false},
		{"unknown mode", AutomationTrigger{StatusID: "review"}, "unknown", 90, false, false},
		{"zero duration", AutomationTrigger{StatusID: "review"}, automationDwellStatus, 0, false, false},
		{"duration above limit", AutomationTrigger{StatusID: "review"}, automationDwellStatus, 525601, false, false},
		{"incompatible field", AutomationTrigger{StatusID: "review", FieldID: "marker"}, automationDwellStatus, 90, false, false},
		{"incompatible deadline", AutomationTrigger{StatusID: "review", Deadline: &AutomationDeadline{Source: automationDeadlinePlannedDueDate}}, automationDwellStatus, 90, false, false},
		{"incompatible node in status mode", AutomationTrigger{StatusID: "review", NodeID: "build"}, automationDwellStatus, 90, false, false},
		{"incompatible status in node mode", AutomationTrigger{WorkflowID: "node-flow", StatusID: "review"}, automationDwellNode, 90, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = automationDwellEventType, typeID
			trigger.Dwell = &AutomationDwell{Source: test.source, DurationMinutes: test.minutes}
			current := definition
			if test.legacy {
				current = nil
			}
			err := configengine.ValidateAutomationTriggerShape(trigger, nil, action)
			if err == nil {
				err = configengine.ValidateAutomationReferences(kinds, current, trigger, nil, action)
			}
			if test.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "invalid_automation_definition" {
				t.Fatalf("expected invalid_automation_definition, got %v", err)
			}
		})
	}
}

func TestAutomationDwellDoesNotChangeEventRuleValidation(t *testing.T) {
	trigger := AutomationTrigger{EventType: "work_item.updated", TypeID: "issue", FieldID: "marker"}
	if automationkit.IsScheduledTrigger(trigger) {
		t.Fatal("ordinary update event became scheduled")
	}
	if err := configengine.ValidateAutomationTriggerShape(trigger, nil, AutomationAction{}); err != nil {
		t.Fatal(err)
	}
	trigger.Dwell = &AutomationDwell{Source: automationDwellStatus, DurationMinutes: 1}
	if err := configengine.ValidateAutomationTriggerShape(trigger, nil, AutomationAction{}); err == nil {
		t.Fatal("ordinary event accepted a dwell configuration")
	}
}
