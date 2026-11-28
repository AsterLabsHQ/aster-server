package store

import (
	"errors"
	"testing"
)

func TestTaskTemplateCreateConditionValidation(t *testing.T) {
	classification := Field{ID: "class", Kind: "select", Options: []Option{{ID: "character"}, {ID: "prop"}}, ReadRoleIDs: []string{"artist"}}
	types := map[string]Type{
		"asset":    {ID: "asset", Fields: []Field{classification, {ID: "summary", Kind: "text"}}},
		"delivery": {ID: "delivery", Fields: []Field{classification}},
		"task":     {ID: "task", IsTask: true, Workflow: defaultWorkflow()},
	}
	fallback := TaskTemplate{ID: "fallback", Name: "通用工序", ParentTypeID: "asset", DefaultOnCreate: true,
		Items: []TaskTemplateItem{{ID: "work", TypeID: "task", Title: "任务"}}}
	condition := func(id, field, option string, priority int) TaskTemplate {
		return TaskTemplate{ID: id, Name: id, ParentTypeID: "asset", Items: fallback.Items,
			CreateCondition: &TaskTemplateCreateCondition{FieldID: field, OptionID: option, Priority: priority}}
	}
	character := condition("character", "class", "character", 1)
	prop := condition("prop", "class", "prop", 1000)
	otherParent := condition("other", "class", "character", 1)
	otherParent.ParentTypeID = "delivery"
	if err := normalizeTaskTemplates([]TaskTemplate{fallback, character, prop, otherParent}, types, nil, false); err != nil {
		t.Fatal(err)
	}
	conditionalFallback := prop
	conditionalFallback.DefaultOnCreate = true
	for _, test := range []struct {
		name string
		pack TaskTemplate
		code string
	}{
		{"unknown field", condition("bad", "missing", "character", 2), "invalid_task_template_create_condition"},
		{"field not single select", condition("bad", "summary", "character", 2), "invalid_task_template_create_condition"},
		{"unknown option", condition("bad", "class", "missing", 2), "invalid_task_template_create_condition"},
		{"priority too low", condition("bad", "class", "prop", 0), "invalid_task_template_create_condition"},
		{"priority too high", condition("bad", "class", "prop", 1001), "invalid_task_template_create_condition"},
		{"condition and fallback", conditionalFallback, "invalid_task_template_create_condition"},
		{"same priority", condition("bad", "class", "prop", 1), "duplicate_task_template_create_priority"},
		{"same field and option", condition("bad", "class", "character", 2), "duplicate_task_template_create_condition"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var issue *Error
			err := normalizeTaskTemplates([]TaskTemplate{fallback, character, test.pack}, types, nil, false)
			if !errors.As(err, &issue) || issue.Code != test.code {
				t.Fatalf("wanted %s, got %v", test.code, err)
			}
			var issues []TemplatePublicationLocation
			collectTemplateTaskIssues([]TaskTemplate{fallback, character, test.pack}, types, nil, nil, false,
				func(err error, location TemplatePublicationLocation) {
					if !errors.As(err, &issue) || issue.Code != test.code {
						t.Fatalf("wanted preflight issue %s, got %v", test.code, err)
					}
					issues = append(issues, location)
				})
			if len(issues) != 1 || issues[0].Section != "taskTemplates" || issues[0].ID != test.pack.ID {
				t.Fatalf("wanted location for %s; got %+v", test.pack.ID, issues)
			}
		})
	}
}

func TestProjectTemplatePreviewHidesRestrictedTaskConditions(t *testing.T) {
	contents := projectTemplateContents{config: ProjectConfig{
		Types: []Type{{ID: "asset", Fields: []Field{
			{ID: "restricted-role", ReadRoleIDs: []string{"artist"}},
			{ID: "restricted-group", ReadGroupIDs: []string{"crew"}},
			{ID: "public"},
		}}},
		TaskTemplates: []TaskTemplate{
			{ID: "uses-role", ParentTypeID: "asset", CreateCondition: &TaskTemplateCreateCondition{FieldID: "restricted-role"}},
			{ID: "uses-group", ParentTypeID: "asset", CreateCondition: &TaskTemplateCreateCondition{FieldID: "restricted-group"}},
			{ID: "uses-public", ParentTypeID: "asset", CreateCondition: &TaskTemplateCreateCondition{FieldID: "public"}},
		},
	}}
	original := contents.config.TaskTemplates
	member, _, _ := contents.preview(false)
	if len(member.TaskTemplates) != 3 || member.TaskTemplates[0].CreateCondition != nil || member.TaskTemplates[1].CreateCondition != nil ||
		member.TaskTemplates[2].CreateCondition == nil {
		t.Fatalf("incorrectly projected rule configuration: %+v", member.TaskTemplates)
	}
	for _, task := range original {
		if task.CreateCondition == nil {
			t.Fatalf("member projection mutated the original rule %s", task.ID)
		}
	}
}
