package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestProjectRoleAppearanceConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, roleID, fieldID, value, lineKey, code string
		restrict, omitGroup                         bool
	}{
		{name: "readable boolean and routing key", roleID: "qa", fieldID: "approved", value: " true ", lineKey: "delivery"},
		{name: "single-select option", roleID: "qa", fieldID: "priority", value: `"urgent"`},
		{name: "routing key alone", roleID: "qa", lineKey: "delivery"},
		{name: "invalid routing key", roleID: "qa", lineKey: "invalid key", code: "invalid_role_appearance_condition"},
		{name: "empty condition group", roleID: "qa", code: "invalid_role_appearance_condition"},
		{name: "missing condition group", roleID: "qa", omitGroup: true, code: "invalid_role_appearance_policy"},
		{name: "unbound role", roleID: "other-role", lineKey: "delivery", code: "invalid_role_appearance_policy"},
		{name: "unbound field", roleID: "qa", fieldID: "unbound", value: "true", code: "invalid_role_appearance_condition"},
		{name: "protected field", roleID: "qa", fieldID: "approved", value: "true", restrict: true, code: "invalid_role_appearance_condition"},
		{name: "unknown option", roleID: "qa", fieldID: "priority", value: `"missing"`, code: "invalid_role_appearance_condition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := projectFormTestConfiguration()
			kind := &config.Types[0]
			policy := RoleAppearancePolicy{Mode: roleAppearanceConditional}
			if !tc.omitGroup {
				group := RoleAppearanceGroup{BusinessLineKey: tc.lineKey}
				if tc.fieldID != "" {
					group.Conditions = []ProjectFormCondition{{FieldID: tc.fieldID, Equals: json.RawMessage(tc.value)}}
				}
				policy.Groups = []RoleAppearanceGroup{group}
			}
			kind.RoleAppearancePolicies = map[string]RoleAppearancePolicy{tc.roleID: policy}
			if tc.restrict {
				kind.FieldBindings[0].ReadRoleIDs = []string{"author"}
			}
			err := normalizeProjectDefinition(&config)
			if err == nil {
				err = validateProjectPublication(config)
			}
			if tc.code != "" {
				var issue *Error
				if !errors.As(err, &issue) || issue.Code != tc.code {
					t.Fatalf("expected %s, got %v", tc.code, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectRoleAppearanceImportRewritesAndIsolatesConditions(t *testing.T) {
	source := ProjectWorkItemType{
		ID: "issue", Key: "issue", Name: "事项",
		RoleAppearancePolicies: map[string]RoleAppearancePolicy{"qa": {
			Mode: roleAppearanceConditional, AllowOverride: true, Groups: []RoleAppearanceGroup{{
				BusinessLineKey: "delivery", Conditions: []ProjectFormCondition{{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}},
			}},
		}},
	}
	role := ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "qa"}
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "priority"}
	component := projectImportComponents(ProjectDefinition{Types: []ProjectWorkItemType{source}})[0]
	if len(component.Dependencies) != 2 || !slices.Contains(component.Dependencies, role) || !slices.Contains(component.Dependencies, field) {
		t.Fatalf("unexpected policy dependencies: %+v", component.Dependencies)
	}
	rewritten := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{
		role: "import-qa", field: "import-priority",
	}, component.Key, component.Name).Definition.(ProjectWorkItemType)
	policy := rewritten.RoleAppearancePolicies["import-qa"]
	if !policy.AllowOverride || len(policy.Groups) != 1 || policy.Groups[0].BusinessLineKey != "delivery" {
		t.Fatalf("unexpected imported policy: %+v", policy)
	}
	condition := policy.Groups[0].Conditions[0]
	if condition.FieldID != "import-priority" || string(condition.Equals) != `"urgent"` {
		t.Fatalf("unexpected imported condition: %+v", condition)
	}
	condition.Equals[1] = 'x'
	if got := string(source.RoleAppearancePolicies["qa"].Groups[0].Conditions[0].Equals); got != `"urgent"` {
		t.Fatalf("import changed source condition value: %s", got)
	}
}

func TestCreateFormRoleAppearanceProjectsReadableGroupsAndDefaults(t *testing.T) {
	roles := []ProjectRoleDefinition{{ID: "qa"}, {ID: "author"}}
	policies := map[string]RoleAppearancePolicy{
		"qa": {Mode: roleAppearanceConditional, Groups: []RoleAppearanceGroup{
			{Conditions: []ProjectFormCondition{{FieldID: "flag", Equals: json.RawMessage("true")}}},
			{Conditions: []ProjectFormCondition{{FieldID: "secret", Equals: json.RawMessage("false")}}},
		}},
	}
	form := RecordForm{RoleAppearancePolicies: policies, ConditionValues: map[string]json.RawMessage{}}
	populateCreateFormRoleAppearance(&form, roles, map[string]json.RawMessage{
		"flag": json.RawMessage("true"), "secret": json.RawMessage("false"),
	}, map[string]bool{"flag": true})
	if form.CanAssignRoles || !slices.EqualFunc(form.RoleDefinitions, roles, func(a, b ProjectRoleDefinition) bool { return a.ID == b.ID }) {
		t.Fatalf("role catalog projection changed assignment access: %+v", form)
	}
	if len(form.RoleAppearancePolicies["qa"].Groups) != 1 || len(form.ConditionValues) != 1 || string(form.ConditionValues["flag"]) != "true" {
		t.Fatalf("expected only the readable group and its default: %+v", form)
	}
	if len(policies["qa"].Groups) != 2 {
		t.Fatal("projection removed groups from the source policy")
	}
}
