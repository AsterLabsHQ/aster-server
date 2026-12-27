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
	kinds := map[string]Type{typeID: {ID: typeID, Fields: []Field{{ID: "marker", Kind: "text"}}}}
	definition := &ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: typeID, WorkflowIDs: []string{"status-flow", "node-flow"}}},
		Workflows: []ProjectWorkflow{
			{ID: "status-flow", Statuses: statuses},
			{ID: "node-flow", Statuses: statuses, NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "build"}}}},
		},
	}
	actions := []AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}}
	for _, test := range []struct {
		name    string
		trigger automationmodel.AutomationTrigger
		source  string
		minutes int
		valid   bool
	}{
		{"authored status in any bound workflow", automationmodel.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 1, true},
		{"specific authored status workflow", automationmodel.AutomationTrigger{StatusID: "review", WorkflowID: "status-flow"}, AutomationDwellStatus, 525600, true},
		{"specific node", automationmodel.AutomationTrigger{WorkflowID: "node-flow", NodeIDs: []string{"build"}}, AutomationDwellNode, 30, true},
		{"any node", automationmodel.AutomationTrigger{WorkflowID: "node-flow"}, AutomationDwellNode, 30, true},
		{"authored terminal status", automationmodel.AutomationTrigger{StatusID: "closed"}, AutomationDwellStatus, 90, false},
		{"unbound workflow", automationmodel.AutomationTrigger{StatusID: "review", WorkflowID: "other"}, AutomationDwellStatus, 90, false},
		{"node workflow status", automationmodel.AutomationTrigger{StatusID: "review", WorkflowID: "node-flow"}, AutomationDwellStatus, 90, false},
		{"node from another workflow", automationmodel.AutomationTrigger{WorkflowID: "status-flow", NodeIDs: []string{"build"}}, AutomationDwellNode, 30, false},
		{"missing status", automationmodel.AutomationTrigger{}, AutomationDwellStatus, 60, false},
		{"missing node workflow", automationmodel.AutomationTrigger{NodeIDs: []string{"build"}}, AutomationDwellNode, 60, false},
		{"unknown mode", automationmodel.AutomationTrigger{StatusID: "review"}, "unknown", 90, false},
		{"zero duration", automationmodel.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 0, false},
		{"duration above limit", automationmodel.AutomationTrigger{StatusID: "review"}, AutomationDwellStatus, 525601, false},
		{"incompatible field", automationmodel.AutomationTrigger{StatusID: "review", FieldID: "marker"}, AutomationDwellStatus, 90, false},
		{"incompatible deadline", automationmodel.AutomationTrigger{StatusID: "review", Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate}}, AutomationDwellStatus, 90, false},
		{"incompatible node in status mode", automationmodel.AutomationTrigger{StatusID: "review", NodeIDs: []string{"build"}}, AutomationDwellStatus, 90, false},
		{"incompatible status in node mode", automationmodel.AutomationTrigger{WorkflowID: "node-flow", StatusID: "review"}, AutomationDwellNode, 90, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.EventType, trigger.TypeID = AutomationDwellEventType, typeID
			trigger.Dwell = &automationmodel.AutomationDwell{Source: test.source, DurationMinutes: test.minutes}
			err := ValidateAutomationRuleShape(trigger, "all", nil, actions)
			if err == nil {
				err = ValidateAutomationRuleReferences(kinds, definition, trigger, "all", nil, actions)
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

// A type without a bound workflow runs on the default one, which has no ID.
func TestAutomationOnDefaultWorkflow(t *testing.T) {
	const typeID = "issue"
	workflow := DefaultWorkflow()
	kinds := map[string]Type{typeID: {ID: typeID, Workflow: workflow, Fields: []Field{{ID: "marker", Kind: "text"}}}}
	definition := &ProjectDefinition{Types: []ProjectWorkItemType{{ID: typeID}}, Workflows: []ProjectWorkflow{{ID: "other", Statuses: workflow.Statuses}}}
	edge := workflow.Transitions[0]
	setField := AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"ready"`)}}
	transition := AutomationAction{Kind: "transition_status", FromStatusID: edge.From, ToStatusID: edge.To}
	named, missing := transition, transition
	named.WorkflowID, missing.ToStatusID = "other", "unknown"
	dwell := func(workflowID string) AutomationTrigger {
		return AutomationTrigger{EventType: AutomationDwellEventType, TypeID: typeID, StatusID: workflow.Statuses[0].ID, WorkflowID: workflowID,
			Dwell: &automationmodel.AutomationDwell{Source: AutomationDwellStatus, DurationMinutes: 30}}
	}
	changed := AutomationTrigger{EventType: "work_item.status_changed", TypeID: typeID, StatusID: edge.From}
	for name, test := range map[string]struct {
		trigger AutomationTrigger
		action  AutomationAction
		valid   bool
	}{
		"dwell":                    {dwell(""), setField, true},
		"dwell, other workflow":    {dwell("other"), setField, false},
		"status change":            {changed, setField, true},
		"transition":               {changed, transition, true},
		"transition, other flow":   {changed, named, false},
		"transition, no such edge": {changed, missing, false},
	} {
		err := ValidateAutomationRuleReferences(kinds, definition, test.trigger, "all", nil, []AutomationAction{test.action})
		if (err == nil) != test.valid {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAutomationDwellDoesNotChangeEventRuleValidation(t *testing.T) {
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "issue", FieldID: "marker"}
	if automationmodel.IsScheduledTrigger(trigger) {
		t.Fatal("ordinary update event became scheduled")
	}
	if err := ValidateAutomationRuleShape(trigger, "all", nil, []AutomationAction{{Kind: "set_fields"}}); err != nil {
		t.Fatal(err)
	}
	trigger.Dwell = &automationmodel.AutomationDwell{Source: AutomationDwellStatus, DurationMinutes: 1}
	if err := ValidateAutomationRuleShape(trigger, "all", nil, []AutomationAction{{Kind: "set_fields"}}); err == nil {
		t.Fatal("ordinary event accepted a dwell configuration")
	}
}
