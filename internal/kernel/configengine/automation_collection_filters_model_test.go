package configengine

import (
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/automationcontract"
)

func TestAutomationCollectionFilterModel(t *testing.T) {
	const typeID = "work"
	kind := Type{ID: typeID, Fields: []Field{{ID: "deadline", Kind: "date"}, {ID: "marker", Kind: "text"}},
		Workflow: &Workflow{Statuses: []WorkflowStatus{{ID: "open"}}}}
	kinds := map[string]Type{typeID: kind}
	definition := &ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: typeID, WorkflowIDs: []string{"workflow"}}},
		Workflows: []ProjectWorkflow{{ID: "workflow", Statuses: []WorkflowStatus{{ID: "open"}},
			NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "review"}}}}},
	}
	action := automationcontract.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"marker": json.RawMessage(`"matched"`)}}
	z := 0
	publicDate := automationcontract.AutomationCollectionFilter{Kind: AutomationCollectionFilterDateWindow, Source: AutomationCollectionDateField,
		FromDays: &z, ToDays: &z, FieldID: "deadline"}
	trigger := automationcontract.AutomationTrigger{EventType: AutomationCollectionEventType, TypeID: typeID,
		Collection: &automationcontract.AutomationCollectionSchedule{Frequency: AutomationCollectionDay, Every: 1, StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC"}}
	for _, test := range []struct {
		name       string
		filter     automationcontract.AutomationCollectionFilter
		definition *ProjectDefinition
		validShape bool
		validRefs  bool
	}{
		{"authored status", automationcontract.AutomationCollectionFilter{Kind: "status", Operator: "in", StatusIDs: []string{"open"}, WorkflowID: "workflow"}, definition, true, true},
		{"legacy status", automationcontract.AutomationCollectionFilter{Kind: "status", Operator: "in", StatusIDs: []string{"open"}}, nil, true, true},
		{"authored status needs a workflow", automationcontract.AutomationCollectionFilter{Kind: "status", Operator: "in", StatusIDs: []string{"open"}}, definition, true, false},
		{"wrong bound flow", automationcontract.AutomationCollectionFilter{Kind: "active_node", WorkflowID: "unbound", NodeIDs: []string{"review"}}, definition, true, false},
		{"unknown node", automationcontract.AutomationCollectionFilter{Kind: "workflow_node", WorkflowID: "workflow", NodeIDs: []string{"unknown"}}, definition, true, false},
		{"duplicate category", automationcontract.AutomationCollectionFilter{Kind: "status_category", Operator: "not_in", Categories: []string{"done", "done"}}, definition, false, false},
		{"expected date window", publicDate, definition, true, true},
		{"node planned start date window", automationcontract.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_start_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeID: "review"}, definition, true, true},
		{"node planned due date window", automationcontract.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_due_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeID: "review"}, definition, true, true},
		{"node planned due date needs a single node", automationcontract.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_due_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeIDs: []string{"review"}}, definition, false, false},
		{"node planned date must match a configured node", automationcontract.AutomationCollectionFilter{Kind: "date_window", Source: "node_planned_start_date", FromDays: &z, ToDays: &z, WorkflowID: "workflow", NodeID: "unknown"}, definition, true, false},
		{"incompatible date window source", automationcontract.AutomationCollectionFilter{Kind: "date_window", Source: "planned_due_date", FromDays: &z, ToDays: &z, FieldID: "deadline"}, definition, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger.Collection.Filters = []automationcontract.AutomationCollectionFilter{test.filter}
			if err := ValidateAutomationTriggerShape(trigger, nil, action); (err == nil) != test.validShape {
				t.Fatalf("shape: %v", err)
			}
			if test.validShape {
				if err := ValidateAutomationReferences(kinds, test.definition, trigger, nil, action); (err == nil) != test.validRefs {
					t.Fatalf("references: %v", err)
				}
			}
		})
	}
	trigger.Collection.Filters = []automationcontract.AutomationCollectionFilter{
		{Kind: AutomationCollectionFilterWorkflowNode, WorkflowID: "older-pinned-workflow", NodeIDs: []string{"review"}}, publicDate,
	}
	if err := ValidateAutomationReferencesWithWorkflowCheck(kinds, definition, trigger, nil, action, false); err != nil {
		t.Fatalf("execution rejected pinned workflow selectors: %v", err)
	}
	kind.Fields[0].ReadGroupIDs = []string{"restricted"}
	if err := ValidateAutomationReferencesWithWorkflowCheck(kinds, definition, trigger, nil, action, false); err == nil {
		t.Fatal("execution granted access to a now-restricted date field")
	}
	if err := ValidateAutomationTriggerShape(trigger, make([]automationcontract.AutomationCondition, 19), action); err == nil {
		t.Fatal("accepted more than 20 combined predicates")
	}
}

func TestAutomationCollectionFilterTemplateRewrite(t *testing.T) {
	z := 0
	filters := []automationcontract.AutomationCollectionFilter{
		{Kind: "status", WorkflowID: "flow", Operator: "in", StatusIDs: []string{"review", "open"}},
		{Kind: "active_node", WorkflowID: "flow", NodeIDs: []string{"review", "archive"}},
		{Kind: "date_window", Source: "date_field", FieldID: "date", FromDays: &z, ToDays: &z},
		{Kind: "date_window", Source: "node_completed_date", WorkflowID: "flow", NodeID: "review", FromDays: &z, ToDays: &z},
	}
	trigger := automationcontract.AutomationTrigger{Collection: &automationcontract.AutomationCollectionSchedule{Filters: filters}}
	trigger.NormalizeSelectors()
	result := rewriteImportedTemplateAutomation(automationcontract.AutomationTemplate{Trigger: trigger}, "copied", "Copy", func(kind, id string) string {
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
