package configengine

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestReviewElementTemplateImportRewritesLibraryAndNodeResources(t *testing.T) {
	ownerConditions := []ProjectNodeCondition{{FieldID: "priority", Equals: json.RawMessage("true")}}
	optional := false
	emptyConditions := []ProjectNodeCondition{}
	source := projectTemplateContentsFor(ProjectDefinition{
		Types: []ProjectWorkItemType{{ID: "check", Key: "check", Name: "Check", WorkflowIDs: []string{"check-flow"}}},
		Fields: []ProjectField{
			{ID: "priority", Key: "priority", Name: "Priority"},
			{ID: "checklist", Key: "checklist", Name: "Checklist"},
		},
		Workflows: []ProjectWorkflow{
			{ID: "check-flow", Key: "check-flow", Name: "Check workflow"},
			{ID: "review-flow", Key: "review-flow", Name: "Review workflow", NodeFlow: &ProjectNodeFlow{
				Nodes: []ProjectWorkflowNode{
					{ID: "review", PlanDeliverables: &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{
						ID: "direct", ElementKey: "check-api",
						Overrides: &ProjectReviewElementOverrides{Conditions: &emptyConditions, RequireCompletion: &optional},
					}}}},
					{ID: "resource-review", ResourceID: "review-resource"},
				},
			}},
		},
		NodeResources: []ProjectNodeResource{{
			ID: "review-resource", Key: "review-resource", Name: "Review resource",
			PlanDeliverables: &ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{{
				ID: "linked", ElementKey: "check-api", Overrides: &ProjectReviewElementOverrides{Conditions: &ownerConditions},
			}}},
		}},
		ReviewElements: []ProjectReviewElementDefinition{
			{Key: "check-api", Title: "API review", TargetTypeID: "check", WorkflowID: "check-flow", RequireCompletion: true,
				Conditions: ownerConditions, Values: map[string]json.RawMessage{"checklist": json.RawMessage(`"Copied values"`)}},
			{Key: "unreferenced", Title: "Unused"},
		},
	}, nil, nil, nil, nil, nil)
	target := projectTemplateContentsFor(ProjectDefinition{ReviewElements: []ProjectReviewElementDefinition{
		{Key: "check-api", Title: "API review", TargetTypeID: "existing"},
	}}, nil, nil, nil, nil, nil)
	selections := []ProjectTemplateImportReference{{Kind: projectDefinitionWorkflow, ID: "review-flow"}}
	rename := func(kind, id, key, name string) ProjectTemplateImportRename {
		return ProjectTemplateImportRename{ProjectTemplateImportReference: ProjectTemplateImportReference{Kind: kind, ID: id},
			TargetKey: key, TargetName: name}
	}
	renames := []ProjectTemplateImportRename{
		rename(projectDefinitionReviewElement, "check-api", "api-review-copy", "API review"),
		rename(projectDefinitionType, "check", "api-check", "API check"),
		rename(projectDefinitionWorkflow, "check-flow", "api-check-flow", "API check workflow"),
		rename(projectDefinitionField, "priority", "api-priority", "API priority"),
		rename(projectDefinitionField, "checklist", "api-checklist", "API checklist"),
	}
	merged, items, err := planProjectTemplateImport(source, target, selections, renames)
	if err != nil {
		t.Fatal(err)
	}
	bySource := make(map[ProjectTemplateImportReference]ProjectTemplateImportItem, len(items))
	for _, item := range items {
		if item.Action != "add" || item.Selected != (item.ID == "review-flow") {
			t.Fatalf("unexpected import decision: %+v", item)
		}
		bySource[item.ProjectTemplateImportReference] = item
	}
	if len(items) != 7 {
		t.Fatalf("expected exactly the selected workflow's dependency closure: %+v", items)
	}
	targetID := func(kind, id string) string {
		return bySource[ProjectTemplateImportReference{Kind: kind, ID: id}].TargetID
	}
	original, element := merged.definition.ReviewElements[0], merged.definition.ReviewElements[1]
	priorityID := targetID(projectDefinitionField, "priority")
	if original.Key != "check-api" || original.TargetTypeID != "existing" || element.Key != "api-review-copy" ||
		targetID(projectDefinitionReviewElement, "check-api") != element.Key ||
		element.TargetTypeID != targetID(projectDefinitionType, "check") || element.WorkflowID != targetID(projectDefinitionWorkflow, "check-flow") ||
		element.Conditions[0].FieldID != priorityID || string(element.Values[targetID(projectDefinitionField, "checklist")]) != `"Copied values"` {
		t.Fatalf("library definition did not preserve the existing item and rewrite the new one: %+v", merged.definition.ReviewElements)
	}
	workflows := indexBy(merged.definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	direct := workflows["review-flow"].NodeFlow.Nodes[0].PlanDeliverables.Generate[0]
	linked := merged.definition.NodeResources[0].PlanDeliverables.Generate[0]
	if direct.ElementKey != element.Key || direct.Overrides.Conditions == nil || len(*direct.Overrides.Conditions) != 0 ||
		direct.Overrides.RequireCompletion == nil || *direct.Overrides.RequireCompletion ||
		linked.ElementKey != element.Key || (*linked.Overrides.Conditions)[0].FieldID != priorityID ||
		(*source.definition.NodeResources[0].PlanDeliverables.Generate[0].Overrides.Conditions)[0].FieldID != "priority" {
		t.Fatalf("node/resource references did not preserve override semantics: %+v, %+v", direct, linked)
	}
	imported := projectTemplateImportSubset(merged, items)
	if len(imported.definition.ReviewElements) != 1 || imported.definition.ReviewElements[0].Key != element.Key {
		t.Fatalf("partial import did not retain the selected reference's matching library definition: %+v", imported.definition)
	}
}

func TestReviewElementTemplateSnapshotAndThreeWayUpgradeByKey(t *testing.T) {
	makeContents := func(title string, required, configured bool) projectTemplateContents {
		definition := ProjectDefinition{
			ReviewElements: []ProjectReviewElementDefinition{{
				Key: "capacity", Title: title, TargetTypeID: "check", RequireCompletion: required, Trimmable: configured,
			}},
		}
		return projectTemplateContentsFor(definition, nil, nil, nil, nil, nil)
	}
	base := makeContents("Capacity", false, false)
	local := makeContents("Project capacity", false, true)
	local.definition.ReviewElements = append(local.definition.ReviewElements, ProjectReviewElementDefinition{
		Key: "local-check", Title: "Project-only review", TargetTypeID: "check",
	})
	incoming := makeContents("Template capacity", true, false)
	const itemID = "definition.reviewElements/capacity"
	merged, changes, err := mergeTemplateUpgradeContents(base, local, incoming, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].ID != itemID || changes[0].ObjectID != "capacity" || changes[0].Name != "Template capacity" ||
		changes[0].Action != "conflict" || !slices.Equal(changes[0].Fields, []string{"title"}) {
		t.Fatalf("upgrade did not key and present the title conflict: %+v", changes)
	}
	element := merged.definition.ReviewElements[0]
	if element.Title != "Project capacity" || !element.Trimmable || !element.RequireCompletion ||
		merged.definition.ReviewElements[1].Key != "local-check" {
		t.Fatalf("upgrade did not merge independent edits and retain the project-only item: %+v", merged.definition.ReviewElements)
	}
	resolved, _, err := mergeTemplateUpgradeContents(base, local, incoming, map[string]string{itemID: "template"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.definition.ReviewElements[0].Title != "Template capacity" {
		t.Fatalf("template resolution did not apply: %+v", resolved.definition.ReviewElements)
	}
	snapshot, err := resolved.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	copied, err := decodeProjectTemplateSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(copied.definition.ReviewElements, resolved.definition.ReviewElements) {
		t.Fatalf("template snapshot lost review elements: %+v", copied.definition.ReviewElements)
	}
}

func TestReviewElementDefinitionImpactAndHistory(t *testing.T) {
	makeDefinition := func(title string) ProjectDefinition {
		return ProjectDefinition{
			Types: []ProjectWorkItemType{{ID: "parent", WorkflowIDs: []string{"review"}}},
			Workflows: []ProjectWorkflow{{ID: "review", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{{
				ID: "review", ResourceID: "library",
			}}}}},
			NodeResources: []ProjectNodeResource{{ID: "library", PlanDeliverables: &ProjectPlanDeliverables{
				Generate: []ProjectPlanDeliverableGeneration{{ID: "check", ElementKey: "capacity"}},
			}}},
			ReviewElements: []ProjectReviewElementDefinition{{Key: "capacity", Title: title, TargetTypeID: "check"}},
		}
	}
	original, updated := makeDefinition("Capacity"), makeDefinition("Sizing")
	changes, affected, _ := diffProjectDefinitions(original, updated)
	if len(changes) != 1 || changes[0].Kind != "review_element" || changes[0].ID != "capacity" || !affected["parent"] {
		t.Fatalf("library change did not affect the resource's consuming type: changes=%+v affected=%+v", changes, affected)
	}
	history, err := compareProjectDefinitionHistory(original, updated)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 {
		t.Fatalf("expected one element change: %+v", history)
	}
	var before, after ProjectReviewElementDefinition
	if err := json.Unmarshal(history[0].Before, &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(history[0].After, &after); err != nil {
		t.Fatal(err)
	}
	if before.Title != "Capacity" || after.Title != "Sizing" {
		t.Fatalf("history lost original or updated definition: %+v, %+v", before, after)
	}
}
