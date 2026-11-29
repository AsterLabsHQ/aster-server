package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

func TestSpacePlanDeliverableGenerationRequiresCreationDefaults(t *testing.T) {
	config := SpaceConfiguration{
		Types: []SpaceType{
			{ID: "task", Name: "Task", IsTask: true, PlanDeliverables: &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{
				{ID: "artifacts", TargetTypeID: "target", Title: "Review package"},
			}}},
			{ID: "target", Name: "Target", CreateFormID: "build", FieldBindings: []SpaceFieldBinding{
				{FieldID: "required", Required: true},
				{FieldID: "needs-notes", DefaultValue: json.RawMessage("false")},
				{FieldID: "notes"},
			}},
		},
		Fields: []SpaceField{
			{ID: "required", Name: "Required", Kind: "text"},
			{ID: "needs-notes", Name: "Needs notes", Kind: "boolean"},
			{ID: "notes", Name: "Notes", Kind: "text"},
		},
		Forms: []SpaceForm{{ID: "build", TypeID: "target", Context: "create", Fields: []SpaceFormField{
			{FieldID: "required"},
			{FieldID: "needs-notes"},
			{FieldID: "notes", RequiredWhen: &SpaceFormCondition{FieldID: "needs-notes", Equals: json.RawMessage("true")}},
		}}},
	}
	assertRequiredIssue := func() {
		t.Helper()
		var issue error
		var location TemplatePublicationLocation
		visitSpacePublicationIssues(config, func(err error, where TemplatePublicationLocation) bool {
			issue, location = err, where
			return true
		})
		var domain *Error
		if !errors.As(issue, &domain) || domain.Code != "space_plan_deliverable_create_fields_required" ||
			location.Section != "types" || location.ID != "task" || location.ItemID != "artifacts" {
			t.Fatalf("got error %v at %+v, want required defaults issue on the generation binding", issue, location)
		}
	}
	assertRequiredIssue()
	config.Types[1].FieldBindings[0].DefaultValue = json.RawMessage(`"configured"`)
	if err := validateSpacePublication(config); err != nil {
		t.Fatalf("defaults fulfill the required type field and the form condition is inactive: %v", err)
	}
	config.Types[1].FieldBindings[1].DefaultValue = json.RawMessage("true")
	assertRequiredIssue()
	config.Types[1].FieldBindings[2].DefaultValue = json.RawMessage(`"configured notes"`)
	if err := validateSpacePublication(config); err != nil {
		t.Fatalf("defaults fulfill the active required form field: %v", err)
	}
}

func TestSpacePlanDeliverableGenerationValidation(t *testing.T) {
	generate := func(id, target, workflow string) *SpacePlanDeliverables {
		return &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{{
			ID: id, TargetTypeID: target, WorkflowID: workflow, Title: "  Evidence  ",
		}}}
	}
	check := func(t *testing.T, config SpaceConfiguration, code, node string) {
		t.Helper()
		types := indexBy(config.Types, func(kind SpaceType) string { return kind.ID })
		workflows := indexBy(config.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
		var issue error
		var location TemplatePublicationLocation
		visitSpacePlanDeliverableGenerationIssues(config, types, workflows, func(err error, where TemplatePublicationLocation) bool {
			issue, location = err, where
			return true
		})
		if code == "" {
			if issue != nil {
				t.Fatal(issue)
			}
			return
		}
		var domain *Error
		if !errors.As(issue, &domain) || domain.Code != code || location.ItemID != node {
			t.Fatalf("got error %v at %+v, want %s at %s", issue, location, code, node)
		}
	}
	plan := generate("evidence", "review", "review-flow")
	if err := normalizeSpacePlanDeliverables(&plan); err != nil || plan == nil || plan.Generate[0].Title != "Evidence" {
		t.Fatalf("generate-only config was not retained and normalized: %+v, %v", plan, err)
	}
	duplicate := &SpacePlanDeliverables{Generate: append(slices.Clone(plan.Generate), plan.Generate[0])}
	if err := normalizeSpacePlanDeliverables(&duplicate); err == nil {
		t.Fatal("duplicate IDs were accepted on one activity")
	}
	config := SpaceConfiguration{
		Types: []SpaceType{
			{ID: "source", IsTask: true, PlanDeliverables: plan},
			{ID: "review", WorkflowIDs: []string{"review-flow"}},
			{ID: "approval", WorkflowIDs: []string{"approval-flow"}},
		},
		Workflows: []SpaceWorkflow{
			{ID: "review-flow", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{
				{ID: "check", PlanDeliverables: generate("approval", "approval", "approval-flow")},
			}}},
			{ID: "approval-flow", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{ID: "approve"}}}},
		},
	}
	check(t, config, "", "")
	config.Workflows[1].NodeFlow.Nodes[0].PlanDeliverables = generate("review", "review", "")
	check(t, config, "space_plan_deliverable_generation_cycle", "approve")
	config.Workflows[1].NodeFlow.Nodes[0].PlanDeliverables = nil
	config.Types[2].Disabled = true
	check(t, config, "invalid_space_plan_deliverable_target", "check")
	config.Types[2].Disabled = false
	config.Types[2].IsTask = true
	check(t, config, "invalid_space_plan_deliverable_target", "check")
	config.Types[2].IsTask = false
	config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = generate("approval", "approval", "review-flow")
	check(t, config, "invalid_space_plan_deliverable_workflow", "check")
	wide := generate("approval", "approval", "")
	for len(wide.Generate) < maxPlanDeliverableSlots {
		entry := wide.Generate[0]
		entry.ID = entry.ID + "-" + strconv.Itoa(len(wide.Generate))
		wide.Generate = append(wide.Generate, entry)
	}
	config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = wide
	config.Workflows[0].NodeFlow.Nodes = append(config.Workflows[0].NodeFlow.Nodes,
		SpaceWorkflowNode{ID: "check-too", PlanDeliverables: generate("approval", "approval", "")})
	check(t, config, "space_plan_deliverable_generation_limit", "")
}

func TestSpacePlanDeliverableGenerationImportReferences(t *testing.T) {
	plan := &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{{
		ID: "evidence", TargetTypeID: "review", WorkflowID: "review-flow", Title: "Evidence", RequireCompletion: true,
	}}}
	config := SpaceConfiguration{
		Types: []SpaceType{{ID: "source", IsTask: true, PlanDeliverables: plan}, {ID: "review"}},
		Workflows: []SpaceWorkflow{
			{ID: "source-flow", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{ID: "produce",
				Completion: automaticNodeCompletion, AutoCompleteOnDeliverables: true, PlanDeliverables: plan}}}},
			{ID: "review-flow"},
		},
	}
	review := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "review"}
	flow := SpaceDefinitionRef{Kind: spaceDefinitionWorkflow, ID: "review-flow"}
	for _, component := range spaceImportComponents(config) {
		var generation SpacePlanDeliverableGeneration
		switch component.Ref.ID {
		case "source":
			generation = component.Definition.(SpaceType).PlanDeliverables.Generate[0]
		case "source-flow":
			generation = component.Definition.(SpaceWorkflow).NodeFlow.Nodes[0].PlanDeliverables.Generate[0]
		default:
			continue
		}
		if !slices.Equal(component.Dependencies, []SpaceDefinitionRef{review, flow}) || !reflect.DeepEqual(generation, plan.Generate[0]) {
			t.Fatalf("%+v lost its generation references: %+v, %+v", component.Ref, component.Dependencies, generation)
		}
		rewritten := rewriteSpaceImportComponent(component, map[SpaceDefinitionRef]string{review: "new-review", flow: "new-review-flow"}, "", "")
		switch value := rewritten.Definition.(type) {
		case SpaceType:
			generation = value.PlanDeliverables.Generate[0]
		case SpaceWorkflow:
			node := value.NodeFlow.Nodes[0]
			if !node.AutoCompleteOnDeliverables || node.Completion != automaticNodeCompletion {
				t.Fatal("rewritten node lost its automatic deliverable completion mode")
			}
			generation = node.PlanDeliverables.Generate[0]
		}
		if generation.ID != "evidence" || generation.TargetTypeID != "new-review" || generation.WorkflowID != "new-review-flow" || !generation.RequireCompletion {
			t.Fatalf("%+v generation was not rewritten correctly: %+v", component.Ref, generation)
		}
	}
	if plan.Generate[0].TargetTypeID != "review" || plan.Generate[0].WorkflowID != "review-flow" {
		t.Fatal("import rewrites modified the source")
	}
}

func TestSpacePlanDeliverableGenerationImportsValuesAndConditions(t *testing.T) {
	plan := &SpacePlanDeliverables{Generate: []SpacePlanDeliverableGeneration{{
		ID: "perf", TargetTypeID: "element", Title: "容量评估", RequireCompletion: true,
		Values:     map[string]json.RawMessage{"checklist": json.RawMessage(`"压测"`), "area": json.RawMessage(`"backend"`)},
		Conditions: []SpaceNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}},
	}}}
	config := SpaceConfiguration{Types: []SpaceType{{ID: "requirement", PlanDeliverables: plan}, {ID: "element"}}}
	element := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "element"}
	area := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "area"}
	checklist := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "checklist"}
	highload := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "highload"}
	for _, component := range spaceImportComponents(config) {
		if component.Ref.ID != "requirement" {
			continue
		}
		if !slices.Equal(component.Dependencies, []SpaceDefinitionRef{element, area, checklist, highload}) {
			t.Fatalf("generation dependencies = %+v", component.Dependencies)
		}
		rewritten := rewriteSpaceImportComponent(component, map[SpaceDefinitionRef]string{
			checklist: "new-checklist", highload: "new-highload"}, "", "")
		generation := rewritten.Definition.(SpaceType).PlanDeliverables.Generate[0]
		if string(generation.Values["new-checklist"]) != `"压测"` || string(generation.Values["area"]) != `"backend"` ||
			len(generation.Values) != 2 || generation.Conditions[0].FieldID != "new-highload" || string(generation.Conditions[0].Equals) != "true" {
			t.Fatalf("rewritten generation = %+v", generation)
		}
		generation.Conditions[0].Equals[0] = 'f'
	}
	if string(plan.Generate[0].Conditions[0].Equals) != "true" || plan.Generate[0].Values["checklist"] == nil {
		t.Fatal("import rewrites modified the source")
	}
}

func TestNormalizePlanDeliverableGenerationInputs(t *testing.T) {
	valid := SpacePlanDeliverableGeneration{Values: map[string]json.RawMessage{}, Conditions: []SpaceNodeCondition{
		{FieldID: "highload", Equals: json.RawMessage(" true ")}}}
	if err := normalizePlanDeliverableGenerationInputs(&valid); err != nil || valid.Values != nil || string(valid.Conditions[0].Equals) != "true" {
		t.Fatalf("normalized = %+v, %v", valid, err)
	}
	for name, entry := range map[string]SpacePlanDeliverableGeneration{
		"null value":       {Values: map[string]json.RawMessage{"checklist": json.RawMessage("null")}},
		"bad field id":     {Values: map[string]json.RawMessage{"bad id": json.RawMessage(`"x"`)}},
		"numeric equality": {Conditions: []SpaceNodeCondition{{FieldID: "highload", Equals: json.RawMessage("1")}}},
		"missing field":    {Conditions: []SpaceNodeCondition{{Equals: json.RawMessage("true")}}},
	} {
		var issue *Error
		if err := normalizePlanDeliverableGenerationInputs(&entry); !errors.As(err, &issue) || issue.Code != "invalid_space_plan_deliverable_generation" {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}
