package configengine

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

func TestProjectPlanDeliverableGenerationRequiresCreationDefaults(t *testing.T) {
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "task", Name: "Task", IsTask: true, PlanDeliverables: &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{
				{ID: "artifacts", TargetTypeID: "target", Title: "Review package"},
			}}},
			{ID: "target", Name: "Target", CreateFormID: "build", FieldBindings: []ProjectFieldBinding{
				{FieldID: "required", Required: true},
				{FieldID: "needs-notes", DefaultValue: json.RawMessage("false")},
				{FieldID: "notes"},
			}},
		},
		Fields: []ProjectField{
			{ID: "required", Name: "Required", Kind: "text"},
			{ID: "needs-notes", Name: "Needs notes", Kind: "boolean"},
			{ID: "notes", Name: "Notes", Kind: "text"},
		},
		Forms: []ProjectForm{{ID: "build", TypeID: "target", Context: "create", Fields: []ProjectFormField{
			{FieldID: "required"},
			{FieldID: "needs-notes"},
			{FieldID: "notes", RequiredWhen: &ProjectFormCondition{FieldID: "needs-notes", Equals: json.RawMessage("true")}},
		}}},
	}
	assertRequiredIssue := func() {
		t.Helper()
		var issue error
		var location TemplatePublicationLocation
		visitProjectPublicationIssues(config, func(err error, where TemplatePublicationLocation) bool {
			issue, location = err, where
			return true
		})
		var domain *Error
		if !errors.As(issue, &domain) || domain.Code != "project_plan_deliverable_create_fields_required" ||
			location.Section != "types" || location.ID != "task" || location.ItemID != "artifacts" {
			t.Fatalf("got error %v at %+v, want required defaults issue on the generation binding", issue, location)
		}
	}
	assertRequiredIssue()
	config.Types[1].FieldBindings[0].DefaultValue = json.RawMessage(`"configured"`)
	if err := validateProjectPublication(config); err != nil {
		t.Fatalf("defaults fulfill the required type field and the form condition is inactive: %v", err)
	}
	config.Types[1].FieldBindings[1].DefaultValue = json.RawMessage("true")
	assertRequiredIssue()
	config.Types[1].FieldBindings[2].DefaultValue = json.RawMessage(`"configured notes"`)
	if err := validateProjectPublication(config); err != nil {
		t.Fatalf("defaults fulfill the active required form field: %v", err)
	}
}

func TestProjectPlanDeliverableGenerationValidation(t *testing.T) {
	generate := func(id, target, workflow string) *ProjectPlanDeliverables {
		return &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{
			ID: id, TargetTypeID: target, WorkflowID: workflow, Title: "  Evidence  ",
		}}}
	}
	check := func(t *testing.T, config ProjectDefinition, code, node string) {
		t.Helper()
		types := indexBy(config.Types, func(kind ProjectWorkItemType) string { return kind.ID })
		workflows := indexBy(config.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
		var issue error
		var location TemplatePublicationLocation
		visitProjectPlanDeliverableGenerationIssues(config, types, workflows, func(err error, where TemplatePublicationLocation) bool {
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
	if err := normalizeProjectPlanDeliverables(&plan); err != nil || plan == nil || plan.Generate[0].Title != "Evidence" {
		t.Fatalf("generate-only config was not retained and normalized: %+v, %v", plan, err)
	}
	duplicate := &ProjectPlanDeliverables{Generate: append(slices.Clone(plan.Generate), plan.Generate[0])}
	if err := normalizeProjectPlanDeliverables(&duplicate); err == nil {
		t.Fatal("duplicate IDs were accepted on one activity")
	}
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{
			{ID: "source", IsTask: true, PlanDeliverables: plan},
			{ID: "review", WorkflowIDs: []string{"review-flow"}},
			{ID: "approval", WorkflowIDs: []string{"approval-flow"}},
		},
		Workflows: []ProjectWorkflow{
			{ID: "review-flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{
				{ID: "check", PlanDeliverables: generate("approval", "approval", "approval-flow")},
			}}},
			{ID: "approval-flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "approve"}}}},
		},
	}
	check(t, config, "", "")
	config.Workflows[1].NodeFlow.Nodes[0].PlanDeliverables = generate("review", "review", "")
	check(t, config, "project_plan_deliverable_generation_cycle", "approve")
	config.Workflows[1].NodeFlow.Nodes[0].PlanDeliverables = nil
	config.Types[2].Disabled = true
	check(t, config, "invalid_project_plan_deliverable_target", "check")
	config.Types[2].Disabled = false
	config.Types[2].IsTask = true
	check(t, config, "invalid_project_plan_deliverable_target", "check")
	config.Types[2].IsTask = false
	config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = generate("approval", "approval", "review-flow")
	check(t, config, "invalid_project_plan_deliverable_workflow", "check")
	wide := generate("approval", "approval", "")
	for len(wide.Generate) < maxPlanDeliverableSlots {
		entry := wide.Generate[0]
		entry.ID = entry.ID + "-" + strconv.Itoa(len(wide.Generate))
		wide.Generate = append(wide.Generate, entry)
	}
	config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = wide
	config.Workflows[0].NodeFlow.Nodes = append(config.Workflows[0].NodeFlow.Nodes,
		ProjectWorkflowNode{ID: "check-too", PlanDeliverables: generate("approval", "approval", "")})
	check(t, config, "project_plan_deliverable_generation_limit", "")
}

func TestProjectPlanDeliverableGenerationImportReferences(t *testing.T) {
	plan := &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{
		ID: "evidence", TargetTypeID: "review", WorkflowID: "review-flow", Title: "Evidence", RequireCompletion: true,
	}}}
	config := ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "source", IsTask: true, PlanDeliverables: plan}, {ID: "review"}},
		Workflows: []ProjectWorkflow{
			{ID: "source-flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{ID: "produce",
				Completion: automaticNodeCompletion, AutoCompleteOnDeliverables: true, PlanDeliverables: plan}}}},
			{ID: "review-flow"},
		},
	}
	review := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "review"}
	flow := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: "review-flow"}
	for _, component := range projectImportComponents(config) {
		var generation ProjectPlanDeliverableGeneration
		switch component.Ref.ID {
		case "source":
			generation = component.Definition.(ProjectWorkItemType).PlanDeliverables.Generate[0]
		case "source-flow":
			generation = component.Definition.(ProjectWorkflow).NodeFlow.Nodes[0].PlanDeliverables.Generate[0]
		default:
			continue
		}
		if !slices.Equal(component.Dependencies, []ProjectTemplateImportReference{review, flow}) || !reflect.DeepEqual(generation, plan.Generate[0]) {
			t.Fatalf("%+v lost its generation references: %+v, %+v", component.Ref, component.Dependencies, generation)
		}
		rewritten := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{review: "new-review", flow: "new-review-flow"}, "", "")
		switch value := rewritten.Definition.(type) {
		case ProjectWorkItemType:
			generation = value.PlanDeliverables.Generate[0]
		case ProjectWorkflow:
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

func TestProjectPlanDeliverableGenerationImportsValuesAndConditions(t *testing.T) {
	plan := &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{
		ID: "perf", TargetTypeID: "element", Title: "容量评估", RequireCompletion: true,
		Values:     map[string]json.RawMessage{"checklist": json.RawMessage(`"压测"`), "area": json.RawMessage(`"backend"`)},
		Conditions: []ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}},
	}}}
	config := ProjectDefinition{Types: []ProjectWorkItemType{{ID: "requirement", PlanDeliverables: plan}, {ID: "element"}}}
	element := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "element"}
	area := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "area"}
	checklist := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "checklist"}
	highload := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "highload"}
	for _, component := range projectImportComponents(config) {
		if component.Ref.ID != "requirement" {
			continue
		}
		if !slices.Equal(component.Dependencies, []ProjectTemplateImportReference{element, area, checklist, highload}) {
			t.Fatalf("generation dependencies = %+v", component.Dependencies)
		}
		rewritten := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{
			checklist: "new-checklist", highload: "new-highload"}, "", "")
		generation := rewritten.Definition.(ProjectWorkItemType).PlanDeliverables.Generate[0]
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
	valid := ProjectPlanDeliverableGeneration{Values: map[string]json.RawMessage{}, Conditions: []ProjectNodeCondition{
		{FieldID: "highload", Equals: json.RawMessage(" true ")}}}
	if err := normalizePlanDeliverableGenerationInputs(&valid); err != nil || valid.Values != nil || string(valid.Conditions[0].Equals) != "true" {
		t.Fatalf("normalized = %+v, %v", valid, err)
	}
	for name, entry := range map[string]ProjectPlanDeliverableGeneration{
		"null value":       {Values: map[string]json.RawMessage{"checklist": json.RawMessage("null")}},
		"bad field id":     {Values: map[string]json.RawMessage{"bad id": json.RawMessage(`"x"`)}},
		"numeric equality": {Conditions: []ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("1")}}},
		"missing field":    {Conditions: []ProjectNodeCondition{{Equals: json.RawMessage("true")}}},
	} {
		var issue *Error
		if err := normalizePlanDeliverableGenerationInputs(&entry); !errors.As(err, &issue) || issue.Code != "invalid_project_plan_deliverable_generation" {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}
