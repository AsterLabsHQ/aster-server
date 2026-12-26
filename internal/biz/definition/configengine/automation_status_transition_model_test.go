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

func TestAutomationConditionOperatorsAndKinds(t *testing.T) {
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"}
	action := []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"summary": json.RawMessage(`"ok"`)}}}
	kinds := map[string]Type{
		"issue": {
			ID:       "issue",
			Workflow: &Workflow{InitialStatusID: "open", Statuses: []WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "done", Name: "已完成", Category: "done"}}},
			Fields: []Field{
				{ID: "summary", Kind: "text"},
				{ID: "details", Kind: "rich_text"},
				{ID: "link", Kind: "url"},
				{ID: "points", Kind: "number"},
				{ID: "progress", Kind: "percentage"},
				{ID: "urgent", Kind: "boolean"},
				{ID: "target", Kind: "date"},
				{ID: "priority", Kind: "select", Options: []Option{{ID: "low", Label: "低"}, {ID: "high", Label: "高"}}},
				{ID: "labels", Kind: "multi_select", Options: []Option{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}},
				{ID: "tags", Kind: "tags"},
				{ID: "owner", Kind: "member"},
				{ID: "reviewers", Kind: "multi_member"},
				{ID: "hidden", Kind: "text", ReadRoleIDs: []string{"lead"}},
				{ID: "calc", Kind: "formula"},
			},
		},
		"task":    {ID: "task"},
		"private": {ID: "private", Visibility: ParticipantsRecordVisibility},
	}

	for _, tc := range []struct {
		name      string
		match     string
		condition automationmodel.AutomationCondition
		valid     bool
	}{
		{"legacy equals", "", automationmodel.AutomationCondition{FieldID: "priority", Equals: json.RawMessage(`"high"`)}, true},
		{"equals with value", "all", automationmodel.AutomationCondition{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)}, true},
		{"not_equals select", "any", automationmodel.AutomationCondition{FieldID: "priority", Operator: "ne", Value: json.RawMessage(`"low"`)}, true},
		{"equals member", "", automationmodel.AutomationCondition{FieldID: "owner", Operator: "eq", Value: json.RawMessage(`"alice"`)}, true},
		{"any_of select", "", automationmodel.AutomationCondition{FieldID: "priority", Operator: "any_of", Value: json.RawMessage(`["low","high"]`)}, true},
		{"none_of multi_select", "", automationmodel.AutomationCondition{FieldID: "labels", Operator: "none_of", Value: json.RawMessage(`["a"]`)}, true},
		{"any_of tags", "", automationmodel.AutomationCondition{FieldID: "tags", Operator: "any_of", Value: json.RawMessage(`["urgent"]`)}, true},
		{"any_of member", "", automationmodel.AutomationCondition{FieldID: "owner", Operator: "any_of", Value: json.RawMessage(`["alice","bob"]`)}, true},
		{"none_of multi_member", "", automationmodel.AutomationCondition{FieldID: "reviewers", Operator: "none_of", Value: json.RawMessage(`["alice"]`)}, true},
		{"greater number", "", automationmodel.AutomationCondition{FieldID: "points", Operator: "gt", Value: json.RawMessage(`5`)}, true},
		{"less percentage", "", automationmodel.AutomationCondition{FieldID: "progress", Operator: "lt", Value: json.RawMessage(`80`)}, true},
		{"greater date", "", automationmodel.AutomationCondition{FieldID: "target", Operator: "gt", Value: json.RawMessage(`"2026-05-01"`)}, true},
		{"less date", "", automationmodel.AutomationCondition{FieldID: "target", Operator: "lt", Value: json.RawMessage(`"2026-05-31"`)}, true},
		{"contains text", "", automationmodel.AutomationCondition{FieldID: "summary", Operator: "contains", Value: json.RawMessage(`"crash"`)}, true},
		{"contains url", "", automationmodel.AutomationCondition{FieldID: "link", Operator: "contains", Value: json.RawMessage(`"example.org"`)}, true},
		{"contains rich_text", "", automationmodel.AutomationCondition{FieldID: "details", Operator: "contains", Value: json.RawMessage(`"stack"`)}, true},
		{"is_empty date", "", automationmodel.AutomationCondition{FieldID: "target", Operator: "is_empty"}, true},
		{"is_set boolean", "", automationmodel.AutomationCondition{FieldID: "urgent", Operator: "is_set"}, true},
		{"property status equals", "", automationmodel.AutomationCondition{Property: "status", Operator: "eq", Value: json.RawMessage(`"open"`)}, true},
		{"property status any_of", "", automationmodel.AutomationCondition{Property: "status", Operator: "any_of", Value: json.RawMessage(`["open","done"]`)}, true},
		{"property assignee any_of", "", automationmodel.AutomationCondition{Property: "assignee", Operator: "any_of", Value: json.RawMessage(`["alice"]`)}, true},
		{"property assignee is_empty", "", automationmodel.AutomationCondition{Property: "assignee", Operator: "is_empty"}, true},
		{"property type equals", "", automationmodel.AutomationCondition{Property: "type", Operator: "eq", Value: json.RawMessage(`"task"`)}, true},
		{"property due_date less", "", automationmodel.AutomationCondition{Property: "due_date", Operator: "lt", Value: json.RawMessage(`"2026-06-01"`)}, true},
		{"invalid match mode", "xor", automationmodel.AutomationCondition{FieldID: "priority", Equals: json.RawMessage(`"high"`)}, false},
		{"unknown select option", "", automationmodel.AutomationCondition{FieldID: "priority", Operator: "any_of", Value: json.RawMessage(`["missing"]`)}, false},
		{"wrong number operand", "", automationmodel.AutomationCondition{FieldID: "points", Operator: "gt", Value: json.RawMessage(`"5"`)}, false},
		{"wrong date operand", "", automationmodel.AutomationCondition{FieldID: "target", Operator: "lt", Value: json.RawMessage(`"2026-02-30"`)}, false},
		{"contains on number", "", automationmodel.AutomationCondition{FieldID: "points", Operator: "contains", Value: json.RawMessage(`"5"`)}, false},
		{"greater on text", "", automationmodel.AutomationCondition{FieldID: "summary", Operator: "gt", Value: json.RawMessage(`"a"`)}, false},
		{"operand on is_empty", "", automationmodel.AutomationCondition{FieldID: "summary", Operator: "is_empty", Value: json.RawMessage(`""`)}, false},
		{"equals with not_equals", "", automationmodel.AutomationCondition{FieldID: "summary", Operator: "ne", Equals: json.RawMessage(`"a"`)}, false},
		{"both equals and value", "", automationmodel.AutomationCondition{FieldID: "summary", Operator: "eq", Equals: json.RawMessage(`"a"`), Value: json.RawMessage(`"a"`)}, false},
		{"both fieldId and property", "", automationmodel.AutomationCondition{FieldID: "summary", Property: "status", Operator: "is_set"}, false},
		{"hidden field", "", automationmodel.AutomationCondition{FieldID: "hidden", Operator: "is_set"}, false},
		{"removed field", "", automationmodel.AutomationCondition{FieldID: "removed", Operator: "is_set"}, false},
		{"formula field", "", automationmodel.AutomationCondition{FieldID: "calc", Operator: "is_set"}, false},
		{"unknown status property", "", automationmodel.AutomationCondition{Property: "status", Operator: "eq", Value: json.RawMessage(`"unknown"`)}, false},
		{"private type property", "", automationmodel.AutomationCondition{Property: "type", Operator: "eq", Value: json.RawMessage(`"private"`)}, false},
		{"assignee equals rejected", "", automationmodel.AutomationCondition{Property: "assignee", Operator: "eq", Value: json.RawMessage(`"alice"`)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAutomationRuleReferences(kinds, nil, trigger, tc.match, []automationmodel.AutomationCondition{tc.condition}, action)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t, got err=%v", tc.valid, err)
			}
		})
	}
}

func TestAutomationMultiStepActionsAndRequiredTransitionForm(t *testing.T) {
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"}
	kinds := map[string]Type{"issue": {
		ID: "issue",
		Fields: []Field{
			{ID: "note", Kind: "text"},
			{ID: "summary", Kind: "text"},
		},
	}}
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "issue", WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow", FieldBindings: []ProjectFieldBinding{{FieldID: "note"}, {FieldID: "summary"}}}},
		Workflows: []ProjectWorkflow{{
			ID: "flow", InitialStatusID: "open",
			Statuses:    []WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"}},
			Transitions: []ProjectWorkflowTransition{{From: "open", To: "closed", FormID: "close"}},
		}},
		Fields: []ProjectField{{ID: "note", Kind: "text"}, {ID: "summary", Kind: "text"}},
		Forms:  []ProjectForm{{ID: "close", TypeID: "issue", Context: "transition", Fields: []ProjectFormField{{FieldID: "note", Required: true}}}},
	}
	setNote := automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"自动填写"`)}}
	transition := automationmodel.AutomationAction{Kind: AutomationTransitionStatus, WorkflowID: "flow", FromStatusID: "open", ToStatusID: "closed"}
	start, due, badDue := "2026-06-01", "2026-06-10", "2026-05-01"
	setDates := automationmodel.AutomationAction{Kind: AutomationSetDates, StartDate: &start, DueDate: &due}

	if err := ValidateAutomationRuleReferences(kinds, &config, trigger, "all", nil, []automationmodel.AutomationAction{setNote, transition, setDates}); err != nil {
		t.Fatalf("set_fields before required transition and set_dates should succeed: %v", err)
	}
	if err := ValidateAutomationRuleReferences(kinds, &config, trigger, "all", nil, []automationmodel.AutomationAction{transition, setNote}); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("transition before set_fields must fail required form check, got %v", err)
	}
	blankNote := automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"   "`)}}
	if err := ValidateAutomationRuleReferences(kinds, &config, trigger, "all", nil, []automationmodel.AutomationAction{blankNote, transition}); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("blank text in set_fields must not satisfy required transition form, got %v", err)
	}
	if err := ValidateAutomationRuleReferences(kinds, &config, trigger, "all", nil, []automationmodel.AutomationAction{{Kind: AutomationSetDates, StartDate: &start, DueDate: &badDue}}); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("reversed set_dates range must fail, got %v", err)
	}
	for _, dates := range []struct {
		start, due string
		valid      bool
	}{
		{"today", "today+3", true}, {"today-7", "2026-06-10", true}, {"today", "", true}, {"today+999", "today+999", true},
		{"today+3", "today", false}, {"today+0", "", false}, {"today+1000", "", false}, {"tomorrow", "", false}, {"today +1", "", false},
	} {
		action := automationmodel.AutomationAction{Kind: AutomationSetDates, StartDate: &dates.start, DueDate: &dates.due}
		if err := ValidateAutomationRuleReferences(kinds, &config, trigger, "all", nil, []automationmodel.AutomationAction{action}); (err == nil) != dates.valid {
			t.Fatalf("set_dates %q to %q: %v", dates.start, dates.due, err)
		}
	}
	eleven := make([]automationmodel.AutomationAction, 11)
	for i := range eleven {
		eleven[i] = setNote
	}
	if err := ValidateAutomationRuleShape(trigger, "all", nil, eleven); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("more than 10 steps must fail, got %v", err)
	}
	notify := automationmodel.AutomationAction{Kind: AutomationSendNotification, Recipients: []automationmodel.AutomationNotificationRecipient{{Kind: AutomationNotificationRecordAssignees}},
		NotificationTemplate: &NotificationTemplate{Title: "通知"}}
	if err := ValidateAutomationRuleShape(trigger, "all", nil, []automationmodel.AutomationAction{notify, notify}); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("duplicate send_notification steps must fail, got %v", err)
	}

	// Single-step template normalization keeps legacy JSON shape (Action only, Actions nil, ConditionMatch empty).
	singlePreset := automationmodel.AutomationTemplate{
		ID: "single", Name: "单步预设", Trigger: trigger,
		Conditions: []automationmodel.AutomationCondition{{FieldID: "note", Operator: "eq", Value: json.RawMessage(`"ok"`)}},
		Actions:    []automationmodel.AutomationAction{setNote},
	}
	if err := NormalizeAutomationTemplate(&singlePreset, map[string]bool{}); err != nil {
		t.Fatalf("normalize single-step preset: %v", err)
	}
	if singlePreset.Action.Kind != "set_fields" || singlePreset.Actions != nil || singlePreset.ConditionMatch != "" ||
		singlePreset.Conditions[0].Operator != "" || string(singlePreset.Conditions[0].Equals) != `"ok"` {
		t.Fatalf("single-step preset did not keep legacy canonical shape: %+v", singlePreset)
	}

	// Template upgrade merge switching from single-step to multi-step with local edit must not emit both action and actions.
	basePreset := singlePreset
	localPreset := singlePreset
	localPreset.Action = automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"本地修改"`)}}
	incomingPreset := automationmodel.AutomationTemplate{
		ID: "single", Name: "单步预设", Trigger: trigger, Conditions: singlePreset.Conditions,
		Actions: []automationmodel.AutomationAction{setNote, setDates},
	}
	makeContents := func(preset automationmodel.AutomationTemplate) projectTemplateContents {
		return projectTemplateContentsFor(config, nil, nil, []automationmodel.AutomationTemplate{preset}, nil, nil)
	}
	mergedLocal, changes, err := mergeTemplateUpgradeContents(makeContents(basePreset), makeContents(localPreset), makeContents(incomingPreset),
		map[string]string{"automationTemplates/single": "project"}, nil)
	if err != nil {
		t.Fatalf("merge project resolution failed: %v", err)
	}
	if len(changes) != 1 || changes[0].Action != "conflict" || len(mergedLocal.config.AutomationTemplates) != 1 ||
		mergedLocal.config.AutomationTemplates[0].Action.Kind != "set_fields" || len(mergedLocal.config.AutomationTemplates[0].Actions) != 0 {
		t.Fatalf("project resolution mixed action and actions: changes=%+v templates=%+v", changes, mergedLocal.config.AutomationTemplates)
	}
	mergedTemplate, _, err := mergeTemplateUpgradeContents(makeContents(basePreset), makeContents(localPreset), makeContents(incomingPreset),
		map[string]string{"automationTemplates/single": "template"}, nil)
	if err != nil {
		t.Fatalf("merge template resolution failed: %v", err)
	}
	if len(mergedTemplate.config.AutomationTemplates) != 1 || !mergedTemplate.config.AutomationTemplates[0].Action.IsZero() ||
		len(mergedTemplate.config.AutomationTemplates[0].Actions) != 2 {
		t.Fatalf("template resolution did not keep multi-step actions cleanly: %+v", mergedTemplate.config.AutomationTemplates)
	}

	sourceType := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "old-type"}
	sourceField := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "old-note"}
	sourceWorkflow := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "old-flow"}
	multi := projectImportComponent{
		Ref: ProjectTemplateImportReference{Kind: projectTemplateComponentAutomation, ID: "multi"},
		Definition: automationmodel.AutomationTemplate{
			Trigger:        automationmodel.AutomationTrigger{TypeID: sourceType.ID},
			ConditionMatch: "any",
			Conditions: []automationmodel.AutomationCondition{
				{FieldID: sourceField.ID, Operator: "contains", Value: json.RawMessage(`"ok"`)},
				{Property: "type", Operator: "any_of", Value: json.RawMessage(`["old-type"]`)},
			},
			Actions: []automationmodel.AutomationAction{
				{Kind: "set_fields", Values: map[string]json.RawMessage{sourceField.ID: json.RawMessage(`"done"`)}},
				{Kind: AutomationTransitionStatus, WorkflowID: sourceWorkflow.ID, FromStatusID: "open", ToStatusID: "closed"},
				setDates,
			},
		},
	}
	rewritten := rewriteProjectImportComponent(multi, map[ProjectTemplateImportReference]string{
		sourceType: "new-type", sourceField: "new-note", sourceWorkflow: "new-flow",
	}, "", "Multi").Definition.(automationmodel.AutomationTemplate)
	if rewritten.ConditionMatch != "any" || len(rewritten.Actions) != 3 || !rewritten.Action.IsZero() ||
		rewritten.Conditions[0].FieldID != "new-note" || string(rewritten.Conditions[1].Value) != `["new-type"]` ||
		rewritten.Actions[0].Values["new-note"] == nil || rewritten.Actions[1].WorkflowID != "new-flow" ||
		rewritten.Actions[2].StartDate == nil || *rewritten.Actions[2].StartDate != start {
		t.Fatalf("multi-step template import rewrite lost fields: %+v", rewritten)
	}
}
