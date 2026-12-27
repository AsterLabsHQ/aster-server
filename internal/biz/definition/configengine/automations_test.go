package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestAutomationAssigneeReferences(t *testing.T) {
	trigger := AutomationTrigger{EventType: RecordAssigneesChangedEvent, TypeID: "issue"}
	kinds := map[string]Type{"issue": {ID: "issue"}}
	definition := &ProjectDefinition{Types: []ProjectWorkItemType{
		{ID: "issue", RoleIDs: []string{"qa"}},
		{ID: "other", RoleIDs: []string{"reviewer"}},
	}}
	assignees := &automationmodel.AutomationAssignees{Kind: "role", RoleID: "qa", Mode: "replace"}
	actions := []AutomationAction{
		{Kind: AutomationSetAssignees, Assignees: &automationmodel.AutomationAssignees{Kind: "creator", Mode: "add"}},
		{Kind: AutomationSetAssignees, Assignees: assignees},
	}
	for _, executing := range []bool{false, true} {
		if AutomationActionsNeedDefinition(actions[:1], executing) || !AutomationActionsNeedDefinition(actions, executing) {
			t.Fatalf("unexpected definition requirement, executing=%v", executing)
		}
	}
	if err := ValidateAutomationRuleReferences(kinds, definition, trigger, "", nil, actions); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAutomationRuleReferences(kinds, nil, trigger, "", nil, actions); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("missing definition: %v", err)
	}
	assignees.RoleID = "reviewer"
	if err := ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, definition, trigger, "", nil, actions, false); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("role from another type: %v", err)
	}
	actions[1].Kind = "set_fields"
	if err := ValidateAutomationRuleShape(trigger, "", nil, actions); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("assignment on set_fields: %v", err)
	}
}

func TestCollectProjectAutomationIssues(t *testing.T) {
	values := map[string]json.RawMessage{"category": json.RawMessage(`"old"`)}
	set := AutomationAction{Kind: "set_fields", Values: values}
	create := AutomationAction{Kind: "create_record", TypeID: "target", Title: "跟进", Values: values}
	missing := AutomationTrigger{EventType: "work_item.created", TypeID: "missing"}
	config := ProjectConfig{
		Types: []Type{
			{ID: "source", Fields: []Field{{ID: "category", Kind: "select", Options: []Option{{ID: "old", Disabled: true}}}}},
			{ID: "target", Fields: []Field{{ID: "category", Kind: "select", Options: []Option{{ID: "old"}, {ID: "leaf", ParentID: "old"}}}}},
		},
		AutomationTemplates: []AutomationTemplate{
			{ID: "first", Name: "更新", Trigger: missing, Actions: []AutomationAction{set}},
			{ID: "second", Name: "创建", Trigger: missing, Actions: []AutomationAction{create}},
		},
	}
	if !HasNewlyUnavailableOptions(ProjectConfig{}, config) || HasNewlyUnavailableOptions(config, config) {
		t.Fatal("expected published rule checks only for newly unavailable options")
	}
	rules := []automationmodel.AutomationRule{{
		ID: "published", Name: "已发布", Trigger: AutomationTrigger{TypeID: "source"},
		Actions: []AutomationAction{set, create, {Kind: "set_dates"}},
	}}
	var got []string
	CollectProjectAutomationIssues(config, nil, rules, func(err error, location TemplatePublicationLocation) {
		var problem *Error
		if !errors.As(err, &problem) || location.Name == "" {
			t.Fatalf("bad diagnostic: %v at %+v", err, location)
		}
		got = append(got, location.Section+"/"+location.ID+"/"+problem.Code)
	})
	want := []string{
		"automationTemplates/first/invalid_automation_definition",
		"automationTemplates/second/invalid_automation_definition",
		"automationRules/published/field_option_disabled",
		"automationRules/published/field_option_has_children",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}
