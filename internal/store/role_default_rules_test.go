package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestRoleDefaultRuleImportRewritesReferencesAndPreservesBindingKey(t *testing.T) {
	original := ProjectWorkItemType{
		ID: "request", Key: "request", Name: "需求",
		RoleDefaultRules: []RoleDefaultRule{
			{ID: "rule", RoleID: "lead", BindingKey: "project-leads", WorkflowID: "review", BusinessLineKey: "customer-delivery",
				Conditions: []ProjectFormCondition{{FieldID: "classification", Equals: json.RawMessage(`"urgent"`)}}},
		},
	}
	component := projectImportComponents(ProjectDefinition{Types: []ProjectWorkItemType{original}})[0]
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "classification"}
	role := ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "lead"}
	workflow := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "review"}
	if !slices.Equal(component.Dependencies, []ProjectTemplateImportReference{role, workflow, field}) {
		t.Fatalf("missing rule dependencies in component import: %+v", component.Dependencies)
	}
	rewritten := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{
		field: "import-classification", role: "import-lead", workflow: "import-review",
	}, component.Key, component.Name).Definition.(ProjectWorkItemType)
	rule := rewritten.RoleDefaultRules[0]
	if rule.ID != "rule" || rule.BindingKey != "project-leads" || rule.BusinessLineKey != "customer-delivery" || rule.RoleID != "import-lead" ||
		rule.WorkflowID != "import-review" || rule.Conditions[0].FieldID != "import-classification" ||
		string(rule.Conditions[0].Equals) != `"urgent"` {
		t.Fatalf("import failed to map template-local IDs or changed the portable key: %+v", rule)
	}
	rule.Conditions[0].Equals[1] = 'X'
	if got := string(original.RoleDefaultRules[0].Conditions[0].Equals); got != `"urgent"` {
		t.Fatalf("import mutated the source selector: %s", got)
	}
}

func TestRoleDefaultsMatchThePortableBusinessLineAndPreserveExplicitChoices(t *testing.T) {
	kind := ProjectWorkItemType{RoleDefaultRules: []RoleDefaultRule{
		{ID: "escalated", RoleID: "lead", BindingKey: "incident-lead", WorkflowID: "review", BusinessLineKey: "customer-delivery",
			Conditions: []ProjectFormCondition{{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}}},
		{ID: "delivery", RoleID: "lead", BindingKey: "delivery-lead", BusinessLineKey: "customer-delivery"},
		{ID: "ordinary", RoleID: "lead", BindingKey: "standard-lead"},
	}}
	if err := normalizeRoleDefaultRules(kind.RoleDefaultRules); err != nil {
		t.Fatal(err)
	}
	access := recordAccess{roleDefaults: &recordRoleDefaultsSnapshot{bindings: map[string][]string{
		"incident-lead": {"alice"}, "delivery-lead": {"chen"}, "standard-lead": {"dana"},
	}}}
	for _, tc := range []struct {
		name, workflow, businessLineKey string
		explicit                        map[string][]string
		want                            []string
	}{
		{name: "business line and workflow and field match", workflow: "review", businessLineKey: "customer-delivery", want: []string{"alice"}},
		{name: "workflow-specific rule does not match", workflow: "ordinary", businessLineKey: "customer-delivery", want: []string{"chen"}},
		{name: "business line absent", workflow: "review", want: []string{"dana"}},
		{name: "explicit member is retained", workflow: "review", businessLineKey: "customer-delivery", explicit: map[string][]string{"lead": {"emma"}}, want: []string{"emma"}},
		{name: "explicit clear is retained", workflow: "review", businessLineKey: "customer-delivery", explicit: map[string][]string{"lead": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := Record{
				RoleDefinitions: []ProjectRoleDefinition{{ID: "lead"}},
				RoleAssignments: tc.explicit,
				WorkflowID:      tc.workflow,
				Values:          map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
			}
			if err := access.applyRecordRoleDefaults(t.Context(), kind, tc.explicit, &record, tc.businessLineKey); err != nil {
				t.Fatal(err)
			}
			if got := record.RoleAssignments["lead"]; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("assigned %v, expected %v", got, tc.want)
			}
		})
	}
	kind.RoleDefaultRules[0].BusinessLineKey = "invalid key"
	requireWorkflowSelectionValidationCode(t, normalizeRoleDefaultRules(kind.RoleDefaultRules), "invalid_role_default_rule")
}
