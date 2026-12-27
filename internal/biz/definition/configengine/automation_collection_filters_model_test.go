package configengine

import (
	"encoding/json"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

func TestAutomationCollectionFilterModel(t *testing.T) {
	const typeID = "work"
	kind := Type{ID: typeID, Fields: []Field{{ID: "deadline", Kind: "date"}, {ID: "marker", Kind: "text"}}}
	kinds := map[string]Type{typeID: kind}
	definition := &ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: typeID, WorkflowIDs: []string{"workflow"}}},
		Workflows: []ProjectWorkflow{{ID: "workflow", Statuses: []WorkflowStatus{{ID: "open"}},
			NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "review"}}}}},
	}
	actions := []AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"matched"`)}}}
	z := 0
	publicDate := automationmodel.AutomationCollectionFilter{Kind: AutomationCollectionFilterDateWindow, Source: AutomationCollectionDateField,
		FromDays: &z, ToDays: &z, FieldID: "deadline"}
	trigger := automationmodel.AutomationTrigger{EventType: AutomationCollectionEventType, TypeID: typeID,
		Collection: &automationmodel.AutomationCollectionSchedule{Frequency: AutomationCollectionDay, Every: 1, StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC"}}
	for _, test := range []struct {
		name       string
		filter     automationmodel.AutomationCollectionFilter
		validShape bool
		validRefs  bool
	}{
		{"authored status", automationmodel.AutomationCollectionFilter{Kind: "status", Operator: "in", StatusIDs: []string{"open"}, WorkflowID: "workflow"}, true, true},
		{"authored status needs a workflow", automationmodel.AutomationCollectionFilter{Kind: "status", Operator: "in", StatusIDs: []string{"open"}}, true, false},
		{"wrong bound flow", automationmodel.AutomationCollectionFilter{Kind: "active_node", WorkflowID: "unbound", NodeIDs: []string{"review"}}, true, false},
		{"unknown node", automationmodel.AutomationCollectionFilter{Kind: "workflow_node", WorkflowID: "workflow", NodeIDs: []string{"unknown"}}, true, false},
		{"duplicate category", automationmodel.AutomationCollectionFilter{Kind: "status_category", Operator: "not_in", Categories: []string{"done", "done"}}, false, false},
		{"expected date window", publicDate, true, true},
		{"node planned start date window", automationmodel.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_start_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeID: "review"}, true, true},
		{"node planned due date window", automationmodel.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_due_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeID: "review"}, true, true},
		{"node planned due date needs a single node", automationmodel.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_due_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeIDs: []string{"review"}}, false, false},
		{"node planned date must match a configured node", automationmodel.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_start_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeID: "unknown"}, true, false},
		{"incompatible date window source", automationmodel.AutomationCollectionFilter{Kind: "date_window", Source: "planned_due_date", FromDays: &z, ToDays: &z, FieldID: "deadline"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger.Collection.Filters = []automationmodel.AutomationCollectionFilter{test.filter}
			if err := ValidateAutomationRuleShape(trigger, "all", nil, actions); (err == nil) != test.validShape {
				t.Fatalf("shape: %v", err)
			}
			if test.validShape {
				if err := ValidateAutomationRuleReferences(kinds, definition, trigger, "all", nil, actions); (err == nil) != test.validRefs {
					t.Fatalf("references: %v", err)
				}
			}
		})
	}
	unbound := &ProjectDefinition{Types: []ProjectWorkItemType{{ID: typeID}}}
	plain := map[string]Type{typeID: {ID: typeID, Fields: kind.Fields, Workflow: DefaultWorkflow()}}
	for status, valid := range map[string]bool{plain[typeID].Workflow.Statuses[0].ID: true, "unknown": false} {
		trigger.Collection.Filters = []automationmodel.AutomationCollectionFilter{{Kind: "status", Operator: "in", StatusIDs: []string{status}}}
		if err := ValidateAutomationRuleReferences(plain, unbound, trigger, "all", nil, actions); (err == nil) != valid {
			t.Fatalf("status %q of the default workflow: %v", status, err)
		}
	}
	trigger.Collection.Filters = []automationmodel.AutomationCollectionFilter{
		{Kind: AutomationCollectionFilterWorkflowNode, WorkflowID: "older-pinned-workflow", NodeIDs: []string{"review"}}, publicDate,
	}
	if err := ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, definition, trigger, "all", nil, actions, false); err != nil {
		t.Fatalf("execution rejected pinned workflow selectors: %v", err)
	}
	kind.Fields[0].ReadGroupIDs = []string{"restricted"}
	if err := ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, definition, trigger, "all", nil, actions, false); err == nil {
		t.Fatal("execution granted access to a now-restricted date field")
	}
	conditions := make([]automationmodel.AutomationCondition, 19)
	for i := range conditions {
		conditions[i] = automationmodel.AutomationCondition{FieldID: "marker", Operator: "is_set"}
	}
	if err := ValidateAutomationRuleShape(trigger, "all", conditions[:18], actions); err != nil {
		t.Fatalf("rejected exactly 20 combined predicates: %v", err)
	}
	if err := ValidateAutomationRuleShape(trigger, "all", conditions, actions); err == nil {
		t.Fatal("accepted more than 20 combined predicates")
	}
}

func TestAutomationCollectionFilterTemplateRewrite(t *testing.T) {
	z := 0
	filters := []automationmodel.AutomationCollectionFilter{
		{Kind: "status", WorkflowID: "flow", Operator: "in", StatusIDs: []string{"review", "open"}},
		{Kind: "active_node", WorkflowID: "flow", NodeIDs: []string{"review", "archive"}},
		{Kind: "date_window", Source: "date_field", FieldID: "date", FromDays: &z, ToDays: &z},
		{Kind: "date_window", Source: "node_completed_date", WorkflowID: "flow", NodeID: "review", FromDays: &z, ToDays: &z},
	}
	trigger := automationmodel.AutomationTrigger{Collection: &automationmodel.AutomationCollectionSchedule{Filters: filters}}
	trigger.NormalizeSelectors()
	preset := automationmodel.AutomationTemplate{Trigger: trigger, ConditionMatch: "all",
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "item", Title: "Review"}}}
	result := rewriteImportedTemplateAutomation(preset, "copied", "Copy", func(kind, id string) string {
		if id == "" {
			return ""
		}
		return kind + "-" + id
	}).Trigger.Collection.Filters
	if result[0].WorkflowID != "workflow-flow" || result[1].WorkflowID != "workflow-flow" || result[2].FieldID != "field-date" ||
		result[3].WorkflowID != "workflow-flow" || result[3].NodeID != "review" || !slices.Equal(result[0].StatusIDs, []string{"open", "review"}) ||
		!slices.Equal(result[1].NodeIDs, []string{"archive", "review"}) {
		t.Fatalf("incorrect filter remap: %+v", result)
	}
	*result[2].FromDays = 1
	if filters[0].WorkflowID != "flow" || filters[0].StatusIDs[0] != "review" || filters[1].NodeIDs[0] != "review" ||
		filters[2].FieldID != "date" || *filters[2].FromDays != 0 {
		t.Fatal("normalization or import mutated source filters")
	}
}
