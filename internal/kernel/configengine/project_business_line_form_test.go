package configengine

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestProjectBusinessLineFormConfiguration(t *testing.T) {
	condition := func(fieldID, value string) *ProjectFormCondition {
		return &ProjectFormCondition{FieldID: fieldID, Equals: json.RawMessage(value)}
	}
	tests := []struct {
		name           string
		policy         *ProjectBusinessLineForm
		readRestricted bool
		normalizeError string
		publishError   string
		requires       bool
	}{
		{name: "legacy"},
		{name: "required", policy: &ProjectBusinessLineForm{CreateMode: "required"}, requires: true},
		{name: "conditional", policy: &ProjectBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "  true  ")}, requires: true},
		{name: "false condition", policy: &ProjectBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "false")}},
		{name: "hidden with default", policy: &ProjectBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "delivery"}},
		{name: "missing mode", policy: &ProjectBusinessLineForm{}, normalizeError: "invalid_business_line_form"},
		{name: "invalid routing key", policy: &ProjectBusinessLineForm{CreateMode: "optional", DefaultRoutingKey: "bad key"}, normalizeError: "invalid_business_line_form"},
		{name: "hidden condition", policy: &ProjectBusinessLineForm{CreateMode: "hidden", RequiredWhen: condition("priority", "true")}, normalizeError: "invalid_business_line_form"},
		{name: "invalid scalar", policy: &ProjectBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "4")}, normalizeError: "invalid_business_line_form_condition"},
		{name: "missing field", policy: &ProjectBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("unknown", "true")}, publishError: "invalid_business_line_form_condition"},
		{name: "restricted field", policy: &ProjectBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "true")}, readRestricted: true, publishError: "invalid_business_line_form_condition"},
		{name: "wrong scalar kind", policy: &ProjectBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", `"high"`)}, publishError: "invalid_business_line_form_condition"},
	}
	values := map[string]json.RawMessage{"priority": json.RawMessage("true")}
	checkError := func(t *testing.T, err error, want string) {
		t.Helper()
		if want == "" && err == nil {
			return
		}
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != want {
			t.Fatalf("wanted error %q, got %v", want, err)
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := ProjectDefinition{Types: []ProjectWorkItemType{{
				ID: "issue", Key: "issue", Name: "事项", BusinessLineForm: test.policy,
				FieldBindings: []ProjectFieldBinding{{FieldID: "priority"}},
			}}, Fields: []ProjectField{{ID: "priority", Key: "priority", Name: "优先交付", Kind: "boolean"}}}
			if test.readRestricted {
				config.Types[0].FieldBindings[0].ReadGroupIDs = []string{"private"}
			}
			err := normalizeProjectDefinition(&config)
			checkError(t, err, test.normalizeError)
			if err != nil {
				return
			}
			checkError(t, validateProjectPublication(config), test.publishError)
			if test.publishError == "" && projectBusinessLineFormRequired(config.Types[0].BusinessLineForm, values) != test.requires {
				t.Fatalf("unexpected requirement for %+v", config.Types[0].BusinessLineForm)
			}
		})
	}
}

func TestProjectBusinessLineFormImportRewritesFieldAndPreservesRoutingKey(t *testing.T) {
	source := ProjectWorkItemType{ID: "issue", Key: "issue", Name: "事项",
		FieldBindings: []ProjectFieldBinding{{FieldID: "priority"}},
		BusinessLineForm: &ProjectBusinessLineForm{CreateMode: "optional", DefaultRoutingKey: "delivery",
			RequiredWhen: &ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"high"`)}},
	}
	fieldRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "priority"}
	imported := rewriteProjectImportComponent(projectImportComponent{
		Ref: ProjectTemplateImportReference{Kind: projectDefinitionType, ID: source.ID}, Definition: source,
	}, map[ProjectTemplateImportReference]string{fieldRef: "target-priority"}, source.Key, source.Name)
	policy := imported.Definition.(ProjectWorkItemType).BusinessLineForm
	if policy.DefaultRoutingKey != source.BusinessLineForm.DefaultRoutingKey || policy.RequiredWhen.FieldID != "target-priority" ||
		!slices.Equal(imported.Dependencies, []ProjectTemplateImportReference{{Kind: projectDefinitionField, ID: "target-priority"}}) {
		t.Fatalf("business line form was not rewritten alongside its field: %+v / %+v", policy, imported.Dependencies)
	}
	policy.RequiredWhen.Equals[1] = 'x'
	if source.BusinessLineForm.RequiredWhen.FieldID != "priority" || string(source.BusinessLineForm.RequiredWhen.Equals) != `"high"` {
		t.Fatal("import modified the source form")
	}
}

func TestProjectBusinessLineFormOmittedFromRestrictedTypePublicDefinitions(t *testing.T) {
	policy := &ProjectBusinessLineForm{CreateMode: "required", DefaultRoutingKey: "delivery"}
	release := ProjectDefinition{Types: []ProjectWorkItemType{
		{ID: "public", BusinessLineForm: policy},
		{ID: "limited", ReadGroupIDs: []string{"private"}, BusinessLineForm: policy},
	}}
	projected := release
	redactRestrictedDefinitionData(&projected)
	if projected.Types[0].BusinessLineForm == nil || projected.Types[1].BusinessLineForm != nil ||
		release.Types[1].BusinessLineForm == nil {
		t.Fatal("public definition redaction did not preserve the source and respect type access")
	}
}
