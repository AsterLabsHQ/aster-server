package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/platform/errs"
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
	action := automationkit.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name    string
		trigger automationkit.AutomationTrigger
		source  string
		minutes int
		legacy  bool
		valid   bool
	}{
		{"authored status in any bound workflow", automationkit.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 1, false, true},
		{"specific authored status workflow", automationkit.AutomationTrigger{StatusID: "review", WorkflowID: "status-flow"}, AutomationDwellStatus, 525600, false, true},
		{"legacy status", automationkit.AutomationTrigger{StatusID: "todo"}, AutomationDwellStatus, 90, true, true},
		{"specific node", automationkit.AutomationTrigger{WorkflowID: "node-flow", NodeID: "build"}, AutomationDwellNode, 30, false, true},
		{"any node", automationkit.AutomationTrigger{WorkflowID: "node-flow"}, AutomationDwellNode, 30, false, true},
		{"authored terminal status", automationkit.AutomationTrigger{StatusID: "closed"}, AutomationDwellStatus, 90, false, false},
		{"legacy terminal status", automationkit.AutomationTrigger{StatusID: "done"}, AutomationDwellStatus, 90, true, false},
		{"legacy workflow selector", automationkit.AutomationTrigger{StatusID: "todo", WorkflowID: "status-flow"}, AutomationDwellStatus, 90, true, false},
		{"node workflow status", automationkit.AutomationTrigger{StatusID: "review", WorkflowID: "node-flow"}, AutomationDwellStatus, 90, false, false},
		{"node from another workflow", automationkit.AutomationTrigger{WorkflowID: "status-flow", NodeID: "build"}, AutomationDwellNode, 30, false, false},
		{"missing status", automationkit.AutomationTrigger{}, AutomationDwellStatus, 60, false, false},
		{"missing node workflow", automationkit.AutomationTrigger{NodeID: "build"}, AutomationDwellNode, 60, false, false},
		{"unknown mode", automationkit.AutomationTrigger{StatusID: "review"}, "unknown", 90, false, false},
		{"zero duration", automationkit.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 0, false, false},
		{"duration above limit", automationkit.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 525601, false, false},
		{"incompatible field", automationkit.AutomationTrigger{StatusID: "review", FieldID: "marker"}, AutomationDwellStatus, 90, false, false},
		{"incompatible deadline", automationkit.AutomationTrigger{StatusID: "review", Deadline: &automationkit.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate}}, AutomationDwellStatus, 90, false, false},
		{"incompatible node in status mode", automationkit.AutomationTrigger{StatusID: "review", NodeID: "build"}, AutomationDwellStatus, 90, false, false},
		{"incompatible status in node mode", automationkit.AutomationTrigger{WorkflowID: "node-flow", StatusID: "review"}, AutomationDwellNode, 90, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDwellEventType, typeID
			trigger.Dwell = &automationkit.AutomationDwell{Source: test.source, DurationMinutes: test.minutes}
			current := definition
			if test.legacy {
				current = nil
			}
			err := ValidateAutomationTriggerShape(trigger, nil, action)
			if err == nil {
				err = ValidateAutomationReferences(kinds, current, trigger, nil, action)
			}
			if test.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var domain *errs.Error
			if !errors.As(err, &domain) || domain.Code != "invalid_automation_definition" {
				t.Fatalf("expected invalid_automation_definition, got %v", err)
			}
		})
	}
}

func TestAutomationDwellDoesNotChangeEventRuleValidation(t *testing.T) {
	trigger := automationkit.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue", FieldID: "marker"}
	if automationkit.IsScheduledTrigger(trigger) {
		t.Fatal("ordinary update event became scheduled")
	}
	if err := ValidateAutomationTriggerShape(trigger, nil, automationkit.AutomationAction{}); err != nil {
		t.Fatal(err)
	}
	trigger.Dwell = &automationkit.AutomationDwell{Source: AutomationDwellStatus, DurationMinutes: 1}
	if err := ValidateAutomationTriggerShape(trigger, nil, automationkit.AutomationAction{}); err == nil {
		t.Fatal("ordinary event accepted a dwell configuration")
	}
}
