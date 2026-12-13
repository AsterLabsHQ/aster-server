package configengine

import (
	"encoding/json"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestAutomationStatusTransitionActionShape(t *testing.T) {
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"}
	valid := automationmodel.AutomationAction{Kind: AutomationTransitionStatus, WorkflowID: "flow", FromStatusID: "open", ToStatusID: "closed"}
	if err := ValidateAutomationTriggerShape(trigger, nil, valid); err != nil {
		t.Fatalf("valid action: %v", err)
	}
	for _, test := range []struct {
		name   string
		change func(*automationmodel.AutomationAction)
	}{
		{"missing source", func(action *automationmodel.AutomationAction) { action.FromStatusID = "" }},
		{"missing destination", func(action *automationmodel.AutomationAction) { action.ToStatusID = "" }},
		{"same status", func(action *automationmodel.AutomationAction) { action.ToStatusID = action.FromStatusID }},
		{"invalid workflow", func(action *automationmodel.AutomationAction) { action.WorkflowID = "invalid workflow" }},
		{"target type", func(action *automationmodel.AutomationAction) { action.TypeID = "task" }},
		{"title", func(action *automationmodel.AutomationAction) { action.Title = "Some item" }},
		{"values", func(action *automationmodel.AutomationAction) { action.Values = map[string]json.RawMessage{} }},
		{"state selectors on another action", func(action *automationmodel.AutomationAction) { action.Kind = "set_fields" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			action := valid
			test.change(&action)
			if err := ValidateAutomationTriggerShape(trigger, nil, action); !errs.HasCode(err, "invalid_automation_definition") {
				t.Fatalf("expected an invalid automation action, got %v", err)
			}
		})
	}
}

func TestAutomationStatusTransitionTriggerCompatibility(t *testing.T) {
	action := automationmodel.AutomationAction{Kind: AutomationTransitionStatus, WorkflowID: "flow", FromStatusID: "open", ToStatusID: "closed"}
	collection := func(filter automationmodel.AutomationCollectionFilter) automationmodel.AutomationTrigger {
		return automationmodel.AutomationTrigger{EventType: AutomationCollectionEventType, Collection: &automationmodel.AutomationCollectionSchedule{
			Frequency: AutomationCollectionDay, Every: 1, StartDate: "2026-03-01", LocalTime: "09:00", TimeZone: "UTC",
			Filters: []automationmodel.AutomationCollectionFilter{filter},
		}}
	}
	statusFilter := func(workflowID, operator, status string) automationmodel.AutomationTrigger {
		return collection(automationmodel.AutomationCollectionFilter{Kind: AutomationCollectionFilterStatus, WorkflowID: workflowID,
			Operator: operator, StatusIDs: []string{status}})
	}
	dwell := &automationmodel.AutomationDwell{Source: AutomationDwellStatus, DurationMinutes: 10}
	zero := 0
	for _, test := range []struct {
		name    string
		trigger automationmodel.AutomationTrigger
		legacy  bool
		valid   bool
	}{
		{name: "work item created", trigger: automationmodel.AutomationTrigger{EventType: "work_item.created"}, valid: true},
		{name: "event selected matching status", trigger: automationmodel.AutomationTrigger{EventType: "work_item.status_changed", StatusID: "open"}, valid: true},
		{name: "event selected different status", trigger: automationmodel.AutomationTrigger{EventType: "work_item.status_changed", StatusID: "closed"}},
		{name: "dwell selected matching status and workflow", trigger: automationmodel.AutomationTrigger{EventType: AutomationDwellEventType, Dwell: dwell,
			StatusID: "open", WorkflowID: "flow"}, valid: true},
		{name: "status dwell without workflow restriction", trigger: automationmodel.AutomationTrigger{EventType: AutomationDwellEventType, Dwell: dwell,
			StatusID: "open"}, valid: true},
		{name: "dwell different workflow", trigger: automationmodel.AutomationTrigger{EventType: AutomationDwellEventType, Dwell: dwell,
			StatusID: "open", WorkflowID: "other"}},
		{name: "dwell different status", trigger: automationmodel.AutomationTrigger{EventType: AutomationDwellEventType, Dwell: dwell,
			StatusID: "closed", WorkflowID: "flow"}},
		{name: "node completion", trigger: automationmodel.AutomationTrigger{EventType: "work_item.node_completed"}},
		{name: "node dwell", trigger: automationmodel.AutomationTrigger{EventType: AutomationDwellEventType, WorkflowID: "flow",
			Dwell: &automationmodel.AutomationDwell{Source: AutomationDwellNode, DurationMinutes: 10}}},
		{name: "node deadline", trigger: automationmodel.AutomationTrigger{EventType: AutomationDeadlineEventType, WorkflowID: "flow",
			Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlineNodePlannedDue, LocalTime: "09:00", TimeZone: "UTC"}}},
		{name: "work item deadline", trigger: automationmodel.AutomationTrigger{EventType: AutomationDeadlineEventType,
			Deadline: &automationmodel.AutomationDeadline{Source: AutomationDeadlinePlannedDueDate, LocalTime: "09:00", TimeZone: "UTC"}}, valid: true},
		{name: "collection includes source", trigger: statusFilter("flow", "in", "open"), valid: true},
		{name: "collection includes another status", trigger: statusFilter("flow", "in", "closed")},
		{name: "collection excludes source", trigger: statusFilter("flow", "not_in", "open")},
		{name: "collection excludes another status", trigger: statusFilter("flow", "not_in", "closed"), valid: true},
		{name: "collection different workflow", trigger: statusFilter("other", "in", "open")},
		{name: "collection default workflow filter with named action", trigger: statusFilter("", "in", "open")},
		{name: "collection default workflow filter with default action", trigger: statusFilter("", "in", "open"), legacy: true, valid: true},
		{name: "collection active node", trigger: collection(automationmodel.AutomationCollectionFilter{Kind: AutomationCollectionFilterActiveNode,
			WorkflowID: "flow", NodeIDs: []string{"review"}})},
		{name: "collection node date", trigger: collection(automationmodel.AutomationCollectionFilter{Kind: AutomationCollectionFilterDateWindow,
			WorkflowID: "flow", NodeID: "review", Source: AutomationCollectionDateNodeCompleted, FromDays: &zero, ToDays: &zero})},
		{name: "collection status category", trigger: collection(automationmodel.AutomationCollectionFilter{Kind: AutomationCollectionFilterStatusCategory,
			Operator: "in", Categories: []string{"todo"}}), valid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trigger := test.trigger
			trigger.TypeID = "issue"
			if err := ValidateAutomationTriggerShape(trigger, nil, automationmodel.AutomationAction{Kind: "set_fields"}); err != nil {
				t.Fatalf("test trigger itself is invalid: %v", err)
			}
			testAction := action
			if test.legacy {
				testAction.WorkflowID = ""
			}
			if err := ValidateAutomationTriggerShape(trigger, nil, testAction); (err == nil) != test.valid {
				t.Fatalf("expected compatible=%t, got %v", test.valid, err)
			}
		})
	}
}

func TestAutomationStatusTransitionPublication(t *testing.T) {
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"}
	kinds := map[string]Type{"issue": {ID: "issue", Workflow: defaultWorkflow()}}
	legacy := automationmodel.AutomationAction{Kind: AutomationTransitionStatus, FromStatusID: "todo", ToStatusID: "in_progress"}
	if err := ValidateAutomationReferences(kinds, nil, trigger, nil, legacy); err != nil {
		t.Fatalf("legacy state flow: %v", err)
	}
	legacy.ToStatusID = "done"
	if err := ValidateAutomationReferences(kinds, nil, trigger, nil, legacy); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("legacy definition accepted two-hop transition: %v", err)
	}

	for _, test := range []struct {
		name   string
		valid  bool
		change func(*ProjectDefinition, *automationmodel.AutomationAction)
	}{
		{"direct edge with optional form", true, func(*ProjectDefinition, *automationmodel.AutomationAction) {}},
		{"implicit named default", false, func(_ *ProjectDefinition, action *automationmodel.AutomationAction) { action.WorkflowID = "" }},
		{"edge in a different workflow", false, func(_ *ProjectDefinition, action *automationmodel.AutomationAction) { action.WorkflowID = "unbound" }},
		{"node flow", false, func(config *ProjectDefinition, _ *automationmodel.AutomationAction) {
			config.Workflows[0].NodeFlow = &ProjectNodeFlow{}
		}},
		{"reverse edge", false, func(_ *ProjectDefinition, action *automationmodel.AutomationAction) {
			action.FromStatusID, action.ToStatusID = action.ToStatusID, action.FromStatusID
		}},
		{"role required", false, func(config *ProjectDefinition, _ *automationmodel.AutomationAction) {
			config.Workflows[0].Transitions[0].RoleIDs = []string{"reviewer"}
		}},
		{"missing form", false, func(config *ProjectDefinition, _ *automationmodel.AutomationAction) { config.Forms = nil }},
		{"required field", false, func(config *ProjectDefinition, _ *automationmodel.AutomationAction) {
			config.Forms[0].Fields[0].Required = true
		}},
		{"conditionally required field", false, func(config *ProjectDefinition, _ *automationmodel.AutomationAction) {
			config.Forms[0].Fields[0].RequiredWhen = &ProjectFormCondition{FieldID: "flag", Equals: json.RawMessage("true")}
		}},
		{"form role", false, func(config *ProjectDefinition, _ *automationmodel.AutomationAction) {
			config.Forms[0].RequiredRoleIDs = []string{"reviewer"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := ProjectDefinition{
				Types: []ProjectWorkItemType{{ID: "issue", WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow"}},
				Workflows: []ProjectWorkflow{
					{ID: "flow", Transitions: []ProjectWorkflowTransition{{From: "open", To: "closed", FormID: "close"}}},
					{ID: "unbound", Transitions: []ProjectWorkflowTransition{{From: "open", To: "closed"}}},
				},
				Forms: []ProjectForm{{ID: "close", TypeID: "issue", Context: "transition", Fields: []ProjectFormField{{FieldID: "comment"}}}},
			}
			action := automationmodel.AutomationAction{Kind: AutomationTransitionStatus, WorkflowID: "flow", FromStatusID: "open", ToStatusID: "closed"}
			test.change(&config, &action)
			err := ValidateAutomationReferences(kinds, &config, trigger, nil, action)
			if (err == nil) != test.valid {
				t.Fatalf("current definition, valid=%v: %v", test.valid, err)
			}
			if err := ValidateAutomationReferencesWithWorkflowCheck(kinds, &config, trigger, nil, action, true); err != nil {
				t.Fatalf("execution preflight must defer to the record's pinned state edge: %v", err)
			}
		})
	}
}

func TestAutomationStatusTransitionImportRewritesWorkflowReference(t *testing.T) {
	sourceWorkflow := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "old-flow"}
	sourceType := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "old-type"}
	component := projectImportComponent{Ref: ProjectTemplateImportReference{Kind: projectTemplateComponentAutomation, ID: "rule"}, Definition: automationmodel.AutomationTemplate{
		Trigger: automationmodel.AutomationTrigger{TypeID: sourceType.ID}, Action: automationmodel.AutomationAction{Kind: AutomationTransitionStatus,
			WorkflowID: sourceWorkflow.ID, FromStatusID: "open", ToStatusID: "closed"},
	}}
	collected := rewriteProjectImportComponent(component, nil, "", "Rule")
	if !slices.Contains(collected.Dependencies, sourceWorkflow) {
		t.Fatalf("missing action workflow import dependency: %+v", collected.Dependencies)
	}
	result := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{sourceWorkflow: "new-flow", sourceType: "new-type"}, "", "Rule")
	rule := result.Definition.(automationmodel.AutomationTemplate)
	if rule.Trigger.TypeID != "new-type" || rule.Action.WorkflowID != "new-flow" || rule.Action.FromStatusID != "open" || rule.Action.ToStatusID != "closed" {
		t.Fatalf("incorrectly remapped automation rule: %+v", rule)
	}
}
