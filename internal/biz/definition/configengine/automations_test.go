package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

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
			{ID: "first", Name: "更新", Trigger: missing, Action: set},
			{ID: "second", Name: "创建", Trigger: missing, Action: create},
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
