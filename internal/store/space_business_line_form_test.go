package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestSpaceBusinessLineFormConfiguration(t *testing.T) {
	condition := func(fieldID, value string) *SpaceFormCondition {
		return &SpaceFormCondition{FieldID: fieldID, Equals: json.RawMessage(value)}
	}
	tests := []struct {
		name           string
		policy         *SpaceBusinessLineForm
		readRestricted bool
		normalizeError string
		publishError   string
		requires       bool
	}{
		{name: "legacy"},
		{name: "required", policy: &SpaceBusinessLineForm{CreateMode: "required"}, requires: true},
		{name: "conditional", policy: &SpaceBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "  true  ")}, requires: true},
		{name: "false condition", policy: &SpaceBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "false")}},
		{name: "hidden with default", policy: &SpaceBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "delivery"}},
		{name: "missing mode", policy: &SpaceBusinessLineForm{}, normalizeError: "invalid_business_line_form"},
		{name: "invalid routing key", policy: &SpaceBusinessLineForm{CreateMode: "optional", DefaultRoutingKey: "bad key"}, normalizeError: "invalid_business_line_form"},
		{name: "hidden condition", policy: &SpaceBusinessLineForm{CreateMode: "hidden", RequiredWhen: condition("priority", "true")}, normalizeError: "invalid_business_line_form"},
		{name: "invalid scalar", policy: &SpaceBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "4")}, normalizeError: "invalid_business_line_form_condition"},
		{name: "missing field", policy: &SpaceBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("unknown", "true")}, publishError: "invalid_business_line_form_condition"},
		{name: "restricted field", policy: &SpaceBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", "true")}, readRestricted: true, publishError: "invalid_business_line_form_condition"},
		{name: "wrong scalar kind", policy: &SpaceBusinessLineForm{CreateMode: "optional", RequiredWhen: condition("priority", `"high"`)}, publishError: "invalid_business_line_form_condition"},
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
			config := SpaceConfiguration{Types: []SpaceType{{
				ID: "issue", Key: "issue", Name: "事项", BusinessLineForm: test.policy,
				FieldBindings: []SpaceFieldBinding{{FieldID: "priority"}},
			}}, Fields: []SpaceField{{ID: "priority", Key: "priority", Name: "优先交付", Kind: "boolean"}}}
			if test.readRestricted {
				config.Types[0].FieldBindings[0].ReadGroupIDs = []string{"private"}
			}
			err := normalizeSpaceConfiguration(&config)
			checkError(t, err, test.normalizeError)
			if err != nil {
				return
			}
			checkError(t, validateSpacePublication(config), test.publishError)
			if test.publishError == "" && config.Types[0].BusinessLineForm.required(values) != test.requires {
				t.Fatalf("unexpected requirement for %+v", config.Types[0].BusinessLineForm)
			}
		})
	}
}

func TestSpaceBusinessLineFormImportRewritesFieldAndPreservesRoutingKey(t *testing.T) {
	source := SpaceType{ID: "issue", Key: "issue", Name: "事项",
		FieldBindings: []SpaceFieldBinding{{FieldID: "priority"}},
		BusinessLineForm: &SpaceBusinessLineForm{CreateMode: "optional", DefaultRoutingKey: "delivery",
			RequiredWhen: &SpaceFormCondition{FieldID: "priority", Equals: json.RawMessage(`"high"`)}},
	}
	fieldRef := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "priority"}
	imported := rewriteSpaceImportComponent(spaceImportComponent{
		Ref: SpaceDefinitionRef{Kind: spaceDefinitionType, ID: source.ID}, Definition: source,
	}, map[SpaceDefinitionRef]string{fieldRef: "target-priority"}, source.Key, source.Name)
	policy := imported.Definition.(SpaceType).BusinessLineForm
	if policy.DefaultRoutingKey != source.BusinessLineForm.DefaultRoutingKey || policy.RequiredWhen.FieldID != "target-priority" ||
		!slices.Equal(imported.Dependencies, []SpaceDefinitionRef{{Kind: spaceDefinitionField, ID: "target-priority"}}) {
		t.Fatalf("business line form was not rewritten alongside its field: %+v / %+v", policy, imported.Dependencies)
	}
	policy.RequiredWhen.Equals[1] = 'x'
	if source.BusinessLineForm.RequiredWhen.FieldID != "priority" || string(source.BusinessLineForm.RequiredWhen.Equals) != `"high"` {
		t.Fatal("import modified the source form")
	}
}

func TestSpaceBusinessLineFormOmittedFromRestrictedTypePublicDefinitions(t *testing.T) {
	policy := &SpaceBusinessLineForm{CreateMode: "required", DefaultRoutingKey: "delivery"}
	release := SpaceRelease{Configuration: SpaceConfiguration{Types: []SpaceType{
		{ID: "public", BusinessLineForm: policy},
		{ID: "limited", ReadGroupIDs: []string{"private"}, BusinessLineForm: policy},
	}}}
	projected := release
	redactRestrictedDefinitionData(&projected)
	if projected.Configuration.Types[0].BusinessLineForm == nil || projected.Configuration.Types[1].BusinessLineForm != nil ||
		release.Configuration.Types[1].BusinessLineForm == nil {
		t.Fatal("public definition redaction did not preserve the source and respect type access")
	}
}
