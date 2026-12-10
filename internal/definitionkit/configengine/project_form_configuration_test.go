package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func projectFormTestConfiguration() ProjectDefinition {
	return ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "工作项", RoleIDs: []string{"qa", "author"},
				FieldBindings: []ProjectFieldBinding{{FieldID: "approved"}, {FieldID: "priority"}, {FieldID: "evidence"}, {FieldID: "notes"}},
				CreateFormID:  "create", DetailFormID: "detail", DetailFormVariants: []ProjectDetailFormVariant{
					{FormID: "qa-detail", RoleIDs: []string{"qa", "author"}}, {FormID: "detail", RoleIDs: []string{"author"}},
				}},
			{ID: "other", Key: "other", Name: "其他类型"},
		},
		Fields: []ProjectField{
			{ID: "approved", Key: "approved", Name: "审批通过", Kind: "boolean"},
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []Option{{ID: "urgent", Label: "紧急"}}},
			{ID: "evidence", Key: "evidence", Name: "凭证", Kind: "text"},
			{ID: "notes", Key: "notes", Name: "备注", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "未绑定", Kind: "boolean"},
		},
		Roles: []ProjectRoleDefinition{
			{ID: "qa", Key: "qa", Name: "校验"}, {ID: "author", Key: "author", Name: "提交人"},
			{ID: "other-role", Key: "other-role", Name: "其他角色"},
		},
		Forms: []ProjectForm{
			{ID: "create", Key: "create", Name: "创建", TypeID: "issue", Context: "create", RequiredRoleIDs: []string{"qa", "author"},
				Fields: []ProjectFormField{{FieldID: "evidence", RequiredWhen: &ProjectFormCondition{FieldID: "approved", Equals: json.RawMessage(` false `)}}}},
			{ID: "detail", Key: "detail", Name: "详情", TypeID: "issue", Context: "detail",
				Fields: []ProjectFormField{{FieldID: "notes", RequiredWhen: &ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"\u0075rgent"`)}}}},
			{ID: "qa-detail", Key: "qa-detail", Name: "QA 详情", TypeID: "issue", Context: "detail"},
			{ID: "other-create", Key: "other-create", Name: "其他类型创建", TypeID: "other", Context: "create"},
			{ID: "transition", Key: "transition", Name: "流转", TypeID: "issue", Context: "transition", Fields: []ProjectFormField{{FieldID: "evidence"}}},
		},
	}
}

func TestProjectRuntimeFormConfiguration(t *testing.T) {
	config := projectFormTestConfiguration()
	if err := normalizeProjectDefinition(&config); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPublication(config); err != nil {
		t.Fatal(err)
	}
	variants := config.Types[0].DetailFormVariants
	if variants[0].FormID != "qa-detail" || variants[1].FormID != "detail" ||
		!slices.Equal(variants[0].RoleIDs, []string{"author", "qa"}) ||
		!slices.Equal(config.Forms[0].RequiredRoleIDs, []string{"author", "qa"}) {
		t.Fatalf("normalization changed precedence or did not normalize role sets: %+v", config.Types[0])
	}
	trigger := config.Forms[0].Fields[0].RequiredWhen
	if string(trigger.Equals) != "false" || projectFormConditionMatches(trigger, nil) ||
		!projectFormConditionMatches(trigger, map[string]json.RawMessage{"approved": json.RawMessage(`false`)}) ||
		projectFormConditionMatches(trigger, map[string]json.RawMessage{"approved": json.RawMessage(`"false"`)}) {
		t.Fatal("boolean requiredWhen did not distinguish absent, false and text")
	}
	trigger = config.Forms[1].Fields[0].RequiredWhen
	if string(trigger.Equals) != `"urgent"` ||
		!projectFormConditionMatches(trigger, map[string]json.RawMessage{"priority": json.RawMessage(`"\u0075rgent"`)}) {
		t.Fatal("single-select requiredWhen did not compare option IDs semantically")
	}

	// Form definitions already existed before these selectors and must remain valid when left unselected.
	kind := &config.Types[0]
	kind.CreateFormID, kind.DetailFormID, kind.DetailFormVariants = "", "", nil
	if err := validateProjectPublication(config); err != nil {
		t.Fatalf("an unselected form invalidated the existing configuration: %v", err)
	}
}

func TestInvalidProjectRuntimeFormConfiguration(t *testing.T) {
	for _, test := range []struct {
		name   string
		code   string
		change func(*ProjectDefinition)
	}{
		{"missing create form", "invalid_project_form_selector", func(c *ProjectDefinition) { c.Types[0].CreateFormID = "missing" }},
		{"wrong type", "invalid_project_form_selector", func(c *ProjectDefinition) { c.Types[0].CreateFormID = "other-create" }},
		{"wrong detail context", "invalid_project_form_selector", func(c *ProjectDefinition) { c.Types[0].DetailFormID = "transition" }},
		{"empty variant role condition", "invalid_project_form_selector", func(c *ProjectDefinition) { c.Types[0].DetailFormVariants[0].RoleIDs = nil }},
		{"duplicate selector sets", "invalid_project_form_selector", func(c *ProjectDefinition) {
			c.Types[0].DetailFormVariants[1].RoleIDs = []string{"author", "qa"}
		}},
		{"invalid business line key", "invalid_project_form_selector", func(c *ProjectDefinition) {
			c.Types[0].DetailFormVariants[0].BusinessLineKey = "invalid key"
		}},
		{"duplicate business line only selector", "invalid_project_form_selector", func(c *ProjectDefinition) {
			for i := range c.Types[0].DetailFormVariants {
				c.Types[0].DetailFormVariants[i].BusinessLineKey = "quality"
				c.Types[0].DetailFormVariants[i].RoleIDs = nil
			}
		}},
		{"duplicate combined selector", "invalid_project_form_selector", func(c *ProjectDefinition) {
			c.Types[0].DetailFormVariants[0].BusinessLineKey = "quality"
			c.Types[0].DetailFormVariants[1].BusinessLineKey = "quality"
			c.Types[0].DetailFormVariants[1].RoleIDs = []string{"author", "qa"}
		}},
		{"variant role not bound", "invalid_project_form_roles", func(c *ProjectDefinition) {
			c.Types[0].DetailFormVariants[0].RoleIDs = []string{"other-role"}
		}},
		{"create role not bound", "invalid_project_form_roles", func(c *ProjectDefinition) { c.Forms[0].RequiredRoleIDs = []string{"other-role"} }},
		{"required roles in detail", "invalid_project_form_roles", func(c *ProjectDefinition) { c.Forms[1].RequiredRoleIDs = []string{"qa"} }},
		{"transition condition", "invalid_project_form_condition", func(c *ProjectDefinition) {
			c.Forms[4].Fields[0].RequiredWhen = c.Forms[0].Fields[0].RequiredWhen
		}},
		{"self condition", "invalid_project_form_condition", func(c *ProjectDefinition) { c.Forms[0].Fields[0].RequiredWhen.FieldID = "evidence" }},
		{"predicate not bound", "invalid_project_form_condition", func(c *ProjectDefinition) { c.Forms[0].Fields[0].RequiredWhen.FieldID = "unbound" }},
		{"read restricted predicate", "invalid_project_form_condition", func(c *ProjectDefinition) {
			c.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
		}},
		{"boolean instead of option", "invalid_project_form_condition", func(c *ProjectDefinition) {
			c.Forms[1].Fields[0].RequiredWhen.Equals = json.RawMessage(`true`)
		}},
		{"unknown select option", "invalid_project_form_condition", func(c *ProjectDefinition) {
			c.Forms[1].Fields[0].RequiredWhen.Equals = json.RawMessage(`"missing"`)
		}},
		{"missing comparison", "invalid_project_form_condition", func(c *ProjectDefinition) {
			c.Forms[0].Fields[0].RequiredWhen.Equals = nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := projectFormTestConfiguration()
			test.change(&config)
			err := normalizeProjectDefinition(&config)
			if err == nil {
				err = validateProjectPublication(config)
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != test.code {
				t.Fatalf("error = %v, want %s", err, test.code)
			}
		})
	}
}
