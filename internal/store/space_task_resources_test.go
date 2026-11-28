package store

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTaskResourcesImportRewritesLinkedPackAndResourceDependencies(t *testing.T) {
	minutes := 20
	resource := SpaceTaskResource{ID: "review", Key: "review", Name: "Review", TypeID: "task", WorkflowID: "task-workflow",
		InputFieldIDs: []string{"note"}, Values: map[string]json.RawMessage{"note": json.RawMessage(`"expected"`)}, EstimateMinutes: &minutes}
	pack := TaskTemplate{ID: "pack", Name: "Pack", ParentTypeID: "parent", Items: []TaskTemplateItem{
		{ID: "task-a", Title: "Local name", ResourceID: "review", TypeID: "task", WorkflowID: "task-workflow", AssigneeRoleID: "lead"},
	}}
	mappings := map[SpaceDefinitionRef]string{
		{Kind: spaceDefinitionTaskResource, ID: "review"}:    "imported-review",
		{Kind: spaceDefinitionType, ID: "task"}:              "imported-task",
		{Kind: spaceDefinitionType, ID: "parent"}:            "imported-parent",
		{Kind: spaceDefinitionWorkflow, ID: "task-workflow"}: "imported-flow",
		{Kind: spaceDefinitionField, ID: "note"}:             "imported-note",
		{Kind: spaceDefinitionRole, ID: "lead"}:              "imported-lead",
	}
	importTask := func(kind, id string, value any) spaceImportComponent {
		return rewriteSpaceImportComponent(spaceImportComponent{Ref: SpaceDefinitionRef{Kind: kind, ID: id}, Definition: value}, mappings, "new-key", "New name")
	}
	importedResource := importTask(spaceDefinitionTaskResource, resource.ID, resource)
	wantDependencies := []SpaceDefinitionRef{
		{Kind: spaceDefinitionType, ID: "imported-task"}, {Kind: spaceDefinitionWorkflow, ID: "imported-flow"}, {Kind: spaceDefinitionField, ID: "imported-note"},
	}
	if !slices.Equal(importedResource.Dependencies, wantDependencies) {
		t.Fatalf("resource dependency closure changed: got %v, want %v", importedResource.Dependencies, wantDependencies)
	}
	importedPack := importTask(projectTemplateComponentTask, pack.ID, pack)
	if !slices.Contains(importedPack.Dependencies, SpaceDefinitionRef{Kind: spaceDefinitionTaskResource, ID: "imported-review"}) {
		t.Fatalf("pack import did not include the resource: %+v", importedPack.Dependencies)
	}
	config := SpaceConfiguration{}
	appendSpaceImportComponent(&config, importedResource)
	resolved, err := materializeTaskTemplateResources([]TaskTemplate{importedPack.Definition.(TaskTemplate)}, &config, true)
	if err != nil {
		t.Fatal(err)
	}
	item := resolved[0].Items[0]
	if item.TypeID != "imported-task" || item.WorkflowID != "imported-flow" || item.AssigneeRoleID != "imported-lead" || item.ResourceID != "imported-review" ||
		item.Title != "Local name" || !slices.Equal(item.InputFieldIDs, []string{"imported-note"}) || string(item.Values["imported-note"]) != `"expected"` ||
		item.EstimateMinutes == nil || *item.EstimateMinutes != minutes {
		t.Fatalf("pack did not resolve remapped resource fields and local settings: %+v", item)
	}
}
