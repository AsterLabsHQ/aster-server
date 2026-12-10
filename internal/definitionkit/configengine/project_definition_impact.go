package configengine

import (
	"cmp"
	"maps"
	"slices"
)

func diffProjectDefinitions(previous, proposed ProjectDefinition) ([]ProjectDefinitionPublishChange, map[string]bool, map[string]bool) {
	oldCatalog := definitionComponentIndex(projectImportComponents(previous))
	newCatalog := definitionComponentIndex(projectImportComponents(proposed))
	changes := []ProjectDefinitionPublishChange{}
	changed := make(map[ProjectTemplateImportReference]bool)
	recordChange := func(component projectImportComponent, action string) {
		changed[component.Ref] = true
		kind := component.Ref.Kind
		switch kind {
		case projectDefinitionNodeResource:
			kind = "node_resource"
		case projectDefinitionTaskResource:
			kind = "task_resource"
		case projectDefinitionReviewElement:
			kind = "review_element"
		case projectDefinitionAggregateField:
			kind = "aggregate_field"
		case projectDefinitionHierarchyTree:
			kind = "hierarchy_tree"
		}
		changes = append(changes, ProjectDefinitionPublishChange{Kind: kind, ID: component.Ref.ID, Name: component.Name, Action: action})
	}
	for ref, definition := range newCatalog {
		if old, exists := oldCatalog[ref]; !exists {
			recordChange(definition, "added")
		} else if !sameDefinition(old.Definition, definition.Definition) {
			recordChange(definition, "updated")
		}
	}
	for ref, definition := range oldCatalog {
		if _, exists := newCatalog[ref]; !exists {
			recordChange(definition, "removed")
		}
	}
	slices.SortFunc(changes, func(left, right ProjectDefinitionPublishChange) int {
		if order := cmp.Compare(left.Kind, right.Kind); order != 0 {
			return order
		}
		return cmp.Compare(left.ID, right.ID)
	})

	types, taskResources := make(map[string]bool), make(map[string]bool)
	if len(changed) != 0 {
		collectProjectDefinitionImpact(oldCatalog, changed, types, taskResources)
		collectProjectDefinitionImpact(newCatalog, changed, types, taskResources)
	}
	delete(types, "")
	return changes, types, taskResources
}

func collectProjectDefinitionImpact(catalog map[ProjectTemplateImportReference]projectImportComponent, changed map[ProjectTemplateImportReference]bool,
	types, taskResources map[string]bool,
) {
	dependents := make(map[ProjectTemplateImportReference][]ProjectTemplateImportReference)
	for ref, component := range catalog {
		for _, dependency := range component.Dependencies {
			dependents[dependency] = append(dependents[dependency], ref)
		}
	}
	pending := slices.Collect(maps.Keys(changed))
	seen := make(map[ProjectTemplateImportReference]bool)
	for i := 0; i < len(pending); i++ {
		ref := pending[i]
		if seen[ref] {
			continue
		}
		seen[ref] = true
		switch value := catalog[ref].Definition.(type) {
		case ProjectWorkItemType:
			types[value.ID] = true
			// Reaching a consuming type does not change that type's own definition.
			if !changed[ref] {
				continue
			}
		case ProjectForm:
			types[value.TypeID] = true
		case Relation:
			if changed[ref] {
				types[value.SourceTypeID], types[value.TargetTypeID] = true, true
			}
		case ProjectHierarchyTree:
			types[value.RootTypeID] = true
		case ProjectRollup:
			types[value.SourceTypeID] = true
		case ProjectTaskResource:
			types[value.TypeID], taskResources[value.ID] = true, true
		}
		pending = append(pending, dependents[ref]...)
	}
}
