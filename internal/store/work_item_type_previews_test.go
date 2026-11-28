package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTemplateSimulationRejectsDisabledTypeAndAutomaticTaskTarget(t *testing.T) {
	contents := projectTemplateContents{config: ProjectConfig{
		Types: []Type{
			{ID: "parent", Fields: []Field{{ID: "path", Kind: "select", Options: []Option{{ID: "blocked"}, {ID: "ordinary"}}}}},
			{ID: "disabled-child", Disabled: true},
			{ID: "enabled-child"},
		},
		TaskTemplates: []TaskTemplate{
			{ID: "fallback", Name: "默认工序", ParentTypeID: "parent", DefaultOnCreate: true,
				Items: []TaskTemplateItem{{TypeID: "enabled-child"}}},
			{ID: "enabled", Name: "较低优先工序", ParentTypeID: "parent",
				CreateCondition: &TaskTemplateCreateCondition{FieldID: "path", OptionID: "blocked", Priority: 10},
				Items:           []TaskTemplateItem{{TypeID: "enabled-child"}}},
			{ID: "blocked", Name: "最高优先工序", ParentTypeID: "parent",
				CreateCondition: &TaskTemplateCreateCondition{FieldID: "path", OptionID: "blocked", Priority: 1},
				Items:           []TaskTemplateItem{{TypeID: "disabled-child"}}},
		},
	}}
	run := func(typeID, option string) TemplateSimulationResult {
		t.Helper()
		input := TemplateSimulationInput{DraftRevision: 1, TypeID: typeID}
		if option != "" {
			input.Values = map[string]json.RawMessage{"path": json.RawMessage(`"` + option + `"`)}
		}
		result, err := replayTemplateSimulation(t.Context(), nil, "tenant", "space", contents, input)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := run("disabled-child", ""); result.CreationIssue == nil || result.CreationIssue.Code != workItemTypeDisabledCode || result.Status != "" {
		t.Fatalf("disabled type did not stop creation: %+v", result)
	}
	if result := run("parent", "blocked"); result.CreationIssue == nil || result.CreationIssue.Code != workItemTypeDisabledCode ||
		!strings.Contains(result.CreationIssue.Message, "最高优先工序") || result.Status != "" {
		t.Fatalf("selected recipe did not stop creation: %+v", result)
	}
	if result := run("parent", "ordinary"); result.CreationIssue != nil || result.Status == "" {
		t.Fatalf("unselected disabled recipe prevented fallback: %+v", result)
	}
}

func TestProjectSampleTypeIssuesOnlyReportsSampledDisabledTypes(t *testing.T) {
	types := []Type{
		{ID: "task", Name: "研发任务", Disabled: true},
		{ID: "bug", Name: "缺陷", Disabled: true},
		{ID: "unrelated", Name: "与示例无关", Disabled: true},
	}
	issues := projectTemplateSampleTypeIssues("software", types)
	if len(issues) != 2 || issues[0].Code != workItemTypeDisabledCode || !strings.Contains(issues[0].Message, "缺陷") ||
		issues[1].Code != workItemTypeDisabledCode || !strings.Contains(issues[1].Message, "研发任务") {
		t.Fatalf("unexpected sample type issues: %+v", issues)
	}
}
