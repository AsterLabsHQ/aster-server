package configengine

import (
	"encoding/json"
	"errors"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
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
	action := automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	for _, test := range []struct {
		name    string
		trigger automationmodel.AutomationTrigger
		source  string
		minutes int
		legacy  bool
		valid   bool
	}{
		{"authored status in any bound workflow", automationmodel.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 1, false, true},
		{"specific authored status workflow", automationmodel.AutomationTrigger{StatusID: "review", WorkflowID: "status-flow"}, AutomationDwellStatus, 525600, false, true},
		{"legacy status", automationmodel.AutomationTrigger{StatusID: "todo"}, AutomationDwellStatus, 90, true, true},
		{"specific node", automationmodel.AutomationTrigger{WorkflowID: "node-flow", NodeID: "build"}, AutomationDwellNode, 30, false, true},
		{"any node", automationmodel.AutomationTrigger{WorkflowID: "node-flow"}, AutomationDwellNode, 30, false, true},
		{"authored terminal status", automationmodel.AutomationTrigger{StatusID: "closed"}, AutomationDwellStatus, 90, false, false},
		{"legacy terminal status", automationmodel.AutomationTrigger{StatusID: "done"}, AutomationDwellStatus, 90, true, false},
		{"legacy workflow selector", automationmodel.AutomationTrigger{StatusID: "todo", WorkflowID: "status-flow"}, AutomationDwellStatus, 90, true, false},
		{"node workflow status", automationmodel.AutomationTrigger{StatusID: "review", WorkflowID: "node-flow"}, AutomationDwellStatus, 90, false, false},
		{"node from another workflow", automationmodel.AutomationTrigger{WorkflowID: "status-flow", NodeID: "build"}, AutomationDwellNode, 30, false, false},
		{"missing status", automationmodel.AutomationTrigger{}, AutomationDwellStatus, 60, false, false},
		{"missing node workflow", automationmodel.AutomationTrigger{NodeID: "build"}, AutomationDwellNode, 60, false, false},
		{"unknown mode", automationmodel.AutomationTrigger{StatusID: "review"}, "unknown", 90, false, false},
		{"zero duration", automationmodel.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 0, false, false},
		{"duration above limit", automationmodel.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 525601, false, false},
		{"incompatible field", automationmodel.AutomationTrigger{StatusID: "review", FieldID: "marker"}, AutomationDwellStatus, 90, false, false},
		{"incompatible deadline", automationmodel.AutomationTrigger{StatusID: "review", Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate}}, AutomationDwellStatus, 90, false, false},
		{"incompatible node in status mode", automationmodel.AutomationTrigger{StatusID: "review", NodeID: "build"}, AutomationDwellStatus, 90, false, false},
		{"incompatible status in node mode", automationmodel.AutomationTrigger{WorkflowID: "node-flow", StatusID: "review"}, AutomationDwellNode, 90, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDwellEventType, typeID
			trigger.Dwell = &automationmodel.AutomationDwell{Source: test.source, DurationMinutes: test.minutes}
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
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue", FieldID: "marker"}
	if automationmodel.IsScheduledTrigger(trigger) {
		t.Fatal("ordinary update event became scheduled")
	}
	if err := ValidateAutomationTriggerShape(trigger, nil, automationmodel.AutomationAction{}); err != nil {
		t.Fatal(err)
	}
	trigger.Dwell = &automationmodel.AutomationDwell{Source: AutomationDwellStatus, DurationMinutes: 1}
	if err := ValidateAutomationTriggerShape(trigger, nil, automationmodel.AutomationAction{}); err == nil {
		t.Fatal("ordinary event accepted a dwell configuration")
	}
}
