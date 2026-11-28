package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func spaceFormTestConfiguration() SpaceConfiguration {
	return SpaceConfiguration{
		Types: []SpaceType{
			{ID: "issue", Key: "issue", Name: "工作项", RoleIDs: []string{"qa", "author"},
				FieldBindings: []SpaceFieldBinding{{FieldID: "approved"}, {FieldID: "priority"}, {FieldID: "evidence"}, {FieldID: "notes"}},
				CreateFormID:  "create", DetailFormID: "detail", DetailFormVariants: []SpaceDetailFormVariant{
					{FormID: "qa-detail", RoleIDs: []string{"qa", "author"}}, {FormID: "detail", RoleIDs: []string{"author"}},
				}},
			{ID: "other", Key: "other", Name: "其他类型"},
		},
		Fields: []SpaceField{
			{ID: "approved", Key: "approved", Name: "审批通过", Kind: "boolean"},
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []Option{{ID: "urgent", Label: "紧急"}}},
			{ID: "evidence", Key: "evidence", Name: "凭证", Kind: "text"},
			{ID: "notes", Key: "notes", Name: "备注", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "未绑定", Kind: "boolean"},
		},
		Roles: []SpaceRole{
			{ID: "qa", Key: "qa", Name: "校验"}, {ID: "author", Key: "author", Name: "提交人"},
			{ID: "other-role", Key: "other-role", Name: "其他角色"},
		},
		Forms: []SpaceForm{
			{ID: "create", Key: "create", Name: "创建", TypeID: "issue", Context: "create", RequiredRoleIDs: []string{"qa", "author"},
				Fields: []SpaceFormField{{FieldID: "evidence", RequiredWhen: &SpaceFormCondition{FieldID: "approved", Equals: json.RawMessage(` false `)}}}},
			{ID: "detail", Key: "detail", Name: "详情", TypeID: "issue", Context: "detail",
				Fields: []SpaceFormField{{FieldID: "notes", RequiredWhen: &SpaceFormCondition{FieldID: "priority", Equals: json.RawMessage(`"\u0075rgent"`)}}}},
			{ID: "qa-detail", Key: "qa-detail", Name: "QA 详情", TypeID: "issue", Context: "detail"},
			{ID: "other-create", Key: "other-create", Name: "其他类型创建", TypeID: "other", Context: "create"},
			{ID: "transition", Key: "transition", Name: "流转", TypeID: "issue", Context: "transition", Fields: []SpaceFormField{{FieldID: "evidence"}}},
		},
	}
}

func TestSpaceRuntimeFormConfiguration(t *testing.T) {
	config := spaceFormTestConfiguration()
	if err := normalizeSpaceConfiguration(&config); err != nil {
		t.Fatal(err)
	}
	if err := validateSpacePublication(config); err != nil {
		t.Fatal(err)
	}
	variants := config.Types[0].DetailFormVariants
	if variants[0].FormID != "qa-detail" || variants[1].FormID != "detail" ||
		!slices.Equal(variants[0].RoleIDs, []string{"author", "qa"}) ||
		!slices.Equal(config.Forms[0].RequiredRoleIDs, []string{"author", "qa"}) {
		t.Fatalf("normalization changed precedence or did not normalize role sets: %+v", config.Types[0])
	}
	trigger := config.Forms[0].Fields[0].RequiredWhen
	if string(trigger.Equals) != "false" || spaceFormConditionMatches(trigger, nil) ||
		!spaceFormConditionMatches(trigger, map[string]json.RawMessage{"approved": json.RawMessage(`false`)}) ||
		spaceFormConditionMatches(trigger, map[string]json.RawMessage{"approved": json.RawMessage(`"false"`)}) {
		t.Fatal("boolean requiredWhen did not distinguish absent, false and text")
	}
	trigger = config.Forms[1].Fields[0].RequiredWhen
	if string(trigger.Equals) != `"urgent"` ||
		!spaceFormConditionMatches(trigger, map[string]json.RawMessage{"priority": json.RawMessage(`"\u0075rgent"`)}) {
		t.Fatal("single-select requiredWhen did not compare option IDs semantically")
	}

	// Form definitions already existed before these selectors and must remain valid when left unselected.
	kind := &config.Types[0]
	kind.CreateFormID, kind.DetailFormID, kind.DetailFormVariants = "", "", nil
	if err := validateSpacePublication(config); err != nil {
		t.Fatalf("an unselected form invalidated the existing configuration: %v", err)
	}
}

func TestInvalidSpaceRuntimeFormConfiguration(t *testing.T) {
	for _, test := range []struct {
		name   string
		code   string
		change func(*SpaceConfiguration)
	}{
		{"missing create form", "invalid_space_form_selector", func(c *SpaceConfiguration) { c.Types[0].CreateFormID = "missing" }},
		{"wrong type", "invalid_space_form_selector", func(c *SpaceConfiguration) { c.Types[0].CreateFormID = "other-create" }},
		{"wrong detail context", "invalid_space_form_selector", func(c *SpaceConfiguration) { c.Types[0].DetailFormID = "transition" }},
		{"empty variant role condition", "invalid_space_form_selector", func(c *SpaceConfiguration) { c.Types[0].DetailFormVariants[0].RoleIDs = nil }},
		{"duplicate selector sets", "invalid_space_form_selector", func(c *SpaceConfiguration) {
			c.Types[0].DetailFormVariants[1].RoleIDs = []string{"author", "qa"}
		}},
		{"invalid business line key", "invalid_space_form_selector", func(c *SpaceConfiguration) {
			c.Types[0].DetailFormVariants[0].BusinessLineKey = "invalid key"
		}},
		{"duplicate business line only selector", "invalid_space_form_selector", func(c *SpaceConfiguration) {
			for i := range c.Types[0].DetailFormVariants {
				c.Types[0].DetailFormVariants[i].BusinessLineKey = "quality"
				c.Types[0].DetailFormVariants[i].RoleIDs = nil
			}
		}},
		{"duplicate combined selector", "invalid_space_form_selector", func(c *SpaceConfiguration) {
			c.Types[0].DetailFormVariants[0].BusinessLineKey = "quality"
			c.Types[0].DetailFormVariants[1].BusinessLineKey = "quality"
			c.Types[0].DetailFormVariants[1].RoleIDs = []string{"author", "qa"}
		}},
		{"variant role not bound", "invalid_space_form_roles", func(c *SpaceConfiguration) {
			c.Types[0].DetailFormVariants[0].RoleIDs = []string{"other-role"}
		}},
		{"create role not bound", "invalid_space_form_roles", func(c *SpaceConfiguration) { c.Forms[0].RequiredRoleIDs = []string{"other-role"} }},
		{"required roles in detail", "invalid_space_form_roles", func(c *SpaceConfiguration) { c.Forms[1].RequiredRoleIDs = []string{"qa"} }},
		{"transition condition", "invalid_space_form_condition", func(c *SpaceConfiguration) {
			c.Forms[4].Fields[0].RequiredWhen = c.Forms[0].Fields[0].RequiredWhen
		}},
		{"self condition", "invalid_space_form_condition", func(c *SpaceConfiguration) { c.Forms[0].Fields[0].RequiredWhen.FieldID = "evidence" }},
		{"predicate not bound", "invalid_space_form_condition", func(c *SpaceConfiguration) { c.Forms[0].Fields[0].RequiredWhen.FieldID = "unbound" }},
		{"read restricted predicate", "invalid_space_form_condition", func(c *SpaceConfiguration) {
			c.Types[0].FieldBindings[0].ReadRoleIDs = []string{"qa"}
		}},
		{"boolean instead of option", "invalid_space_form_condition", func(c *SpaceConfiguration) {
			c.Forms[1].Fields[0].RequiredWhen.Equals = json.RawMessage(`true`)
		}},
		{"unknown select option", "invalid_space_form_condition", func(c *SpaceConfiguration) {
			c.Forms[1].Fields[0].RequiredWhen.Equals = json.RawMessage(`"missing"`)
		}},
		{"missing comparison", "invalid_space_form_condition", func(c *SpaceConfiguration) {
			c.Forms[0].Fields[0].RequiredWhen.Equals = nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := spaceFormTestConfiguration()
			test.change(&config)
			err := normalizeSpaceConfiguration(&config)
			if err == nil {
				err = validateSpacePublication(config)
			}
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != test.code {
				t.Fatalf("error = %v, want %s", err, test.code)
			}
		})
	}
}
