package configengine

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTaskResourcesImportRewritesLinkedPackAndResourceDependencies(t *testing.T) {
	minutes := 20
	resource := ProjectTaskResource{ID: "review", Key: "review", Name: "Review", TypeID: "task", WorkflowID: "task-workflow",
		InputFieldIDs: []string{"note"}, Values: map[string]json.RawMessage{"note": json.RawMessage(`"expected"`)}, EstimateMinutes: &minutes}
	pack := TaskTemplate{ID: "pack", Name: "Pack", ParentTypeID: "parent", Items: []TaskTemplateItem{
		{ID: "task-a", Title: "Local name", ResourceID: "review", TypeID: "task", WorkflowID: "task-workflow", AssigneeRoleID: "lead"},
	}}
	mappings := map[ProjectTemplateImportReference]string{
		{Kind: projectDefinitionTaskResource, ID: "review"}:    "imported-review",
		{Kind: projectDefinitionType, ID: "task"}:              "imported-task",
		{Kind: projectDefinitionType, ID: "parent"}:            "imported-parent",
		{Kind: projectDefinitionWorkflow, ID: "task-workflow"}: "imported-flow",
		{Kind: projectDefinitionField, ID: "note"}:             "imported-note",
		{Kind: projectDefinitionRole, ID: "lead"}:              "imported-lead",
	}
	importTask := func(kind, id string, value any) projectImportComponent {
		return rewriteProjectImportComponent(projectImportComponent{Ref: ProjectTemplateImportReference{Kind: kind, ID: id}, Definition: value}, mappings, "new-key", "New name")
	}
	importedResource := importTask(projectDefinitionTaskResource, resource.ID, resource)
	wantDependencies := []ProjectTemplateImportReference{
		{Kind: projectDefinitionType, ID: "imported-task"}, {Kind: projectDefinitionWorkflow, ID: "imported-flow"}, {Kind: projectDefinitionField, ID: "imported-note"},
	}
	if !slices.Equal(importedResource.Dependencies, wantDependencies) {
		t.Fatalf("resource dependency closure changed: got %v, want %v", importedResource.Dependencies, wantDependencies)
	}
	importedPack := importTask(projectTemplateComponentTask, pack.ID, pack)
	if !slices.Contains(importedPack.Dependencies, ProjectTemplateImportReference{Kind: projectDefinitionTaskResource, ID: "imported-review"}) {
		t.Fatalf("pack import did not include the resource: %+v", importedPack.Dependencies)
	}
	config := ProjectDefinition{}
	appendProjectImportComponent(&config, importedResource)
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
