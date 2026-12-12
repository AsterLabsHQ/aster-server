package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/contracts/automationcontract"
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
	action := automationcontract.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name    string
		trigger automationcontract.AutomationTrigger
		source  string
		minutes int
		legacy  bool
		valid   bool
	}{
		{"authored status in any bound workflow", automationcontract.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 1, false, true},
		{"specific authored status workflow", automationcontract.AutomationTrigger{StatusID: "review", WorkflowID: "status-flow"}, AutomationDwellStatus, 525600, false, true},
		{"legacy status", automationcontract.AutomationTrigger{StatusID: "todo"}, AutomationDwellStatus, 90, true, true},
		{"specific node", automationcontract.AutomationTrigger{WorkflowID: "node-flow", NodeID: "build"}, AutomationDwellNode, 30, false, true},
		{"any node", automationcontract.AutomationTrigger{WorkflowID: "node-flow"}, AutomationDwellNode, 30, false, true},
		{"authored terminal status", automationcontract.AutomationTrigger{StatusID: "closed"}, AutomationDwellStatus, 90, false, false},
		{"legacy terminal status", automationcontract.AutomationTrigger{StatusID: "done"}, AutomationDwellStatus, 90, true, false},
		{"legacy workflow selector", automationcontract.AutomationTrigger{StatusID: "todo", WorkflowID: "status-flow"}, AutomationDwellStatus, 90, true, false},
		{"node workflow status", automationcontract.AutomationTrigger{StatusID: "review", WorkflowID: "node-flow"}, AutomationDwellStatus, 90, false, false},
		{"node from another workflow", automationcontract.AutomationTrigger{WorkflowID: "status-flow", NodeID: "build"}, AutomationDwellNode, 30, false, false},
		{"missing status", automationcontract.AutomationTrigger{}, AutomationDwellStatus, 60, false, false},
		{"missing node workflow", automationcontract.AutomationTrigger{NodeID: "build"}, AutomationDwellNode, 60, false, false},
		{"unknown mode", automationcontract.AutomationTrigger{StatusID: "review"}, "unknown", 90, false, false},
		{"zero duration", automationcontract.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 0, false, false},
		{"duration above limit", automationcontract.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 525601, false, false},
		{"incompatible field", automationcontract.AutomationTrigger{StatusID: "review", FieldID: "marker"}, AutomationDwellStatus, 90, false, false},
		{"incompatible deadline", automationcontract.AutomationTrigger{StatusID: "review", Deadline: &automationcontract.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate}}, AutomationDwellStatus, 90, false, false},
		{"incompatible node in status mode", automationcontract.AutomationTrigger{StatusID: "review", NodeID: "build"}, AutomationDwellStatus, 90, false, false},
		{"incompatible status in node mode", automationcontract.AutomationTrigger{WorkflowID: "node-flow", StatusID: "review"}, AutomationDwellNode, 90, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDwellEventType, typeID
			trigger.Dwell = &automationcontract.AutomationDwell{Source: test.source, DurationMinutes: test.minutes}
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
	trigger := automationcontract.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue", FieldID: "marker"}
	if automationcontract.IsScheduledTrigger(trigger) {
		t.Fatal("ordinary update event became scheduled")
	}
	if err := ValidateAutomationTriggerShape(trigger, nil, automationcontract.AutomationAction{}); err != nil {
		t.Fatal(err)
	}
	trigger.Dwell = &automationcontract.AutomationDwell{Source: AutomationDwellStatus, DurationMinutes: 1}
	if err := ValidateAutomationTriggerShape(trigger, nil, automationcontract.AutomationAction{}); err == nil {
		t.Fatal("ordinary event accepted a dwell configuration")
	}
}
