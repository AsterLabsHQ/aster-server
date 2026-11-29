package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
)

type ProjectDefinitionPublishChange struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Action string `json:"action"`
}

type ProjectDefinitionPublishTypeImpact struct {
	TypeID              string `json:"typeId"`
	ActiveRecordCount   int64  `json:"activeRecordCount"`
	ArchivedRecordCount int64  `json:"archivedRecordCount"`
}

func projectDefinitionImpact(ctx context.Context, scope configScope, previous, proposed SpaceConfiguration, ambiguousFields map[string]bool) (
	[]ProjectDefinitionPublishChange, []ProjectDefinitionPublishTypeImpact, error,
) {
	changes, affectedTypes, affectedTaskResources := diffProjectDefinitions(previous, proposed, ambiguousFields)
	if len(affectedTaskResources) > 0 {
		var revision int64
		if err := scope.tx.QueryRowContext(ctx, `SELECT current_config_revision FROM projects WHERE (tenant_id, id) = ($1, $2)`,
			scope.args()...).Scan(&revision); err != nil {
			return nil, nil, err
		}
		templates, err := loadTaskTemplates(ctx, scope.tx, scope.tenant, scope.project, revision)
		if err != nil {
			return nil, nil, err
		}
		for _, definition := range templates {
			if slices.ContainsFunc(definition.Items, func(item TaskTemplateItem) bool { return affectedTaskResources[item.ResourceID] }) {
				affectedTypes[definition.ParentTypeID] = true
			}
		}
	}
	if len(affectedTypes) == 0 {
		return changes, []ProjectDefinitionPublishTypeImpact{}, nil
	}

	// Counts describe active and archived work items of each affected type. They
	// do not identify work items whose values or pinned workflow will change.
	impacts, err := queryRows(ctx, scope.tx, func(row scanner) (ProjectDefinitionPublishTypeImpact, error) {
		var item ProjectDefinitionPublishTypeImpact
		err := row.Scan(&item.TypeID, &item.ActiveRecordCount, &item.ArchivedRecordCount)
		return item, err
	}, `SELECT affected.type_id, count(r.id) FILTER (WHERE r.archived_at IS NULL),
		count(r.id) FILTER (WHERE r.archived_at IS NOT NULL)
		FROM unnest($3::text[]) AS affected(type_id)
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.type_id) = ($1, $2, affected.type_id) AND r.deleted_at IS NULL
		GROUP BY affected.type_id ORDER BY affected.type_id COLLATE "C"`, scope.args(slices.Sorted(maps.Keys(affectedTypes)))...)
	if err != nil {
		return nil, nil, err
	}
	return changes, impacts, nil
}

func diffProjectDefinitions(previous, proposed SpaceConfiguration, ambiguousFields map[string]bool) ([]ProjectDefinitionPublishChange, map[string]bool, map[string]bool) {
	oldCatalog := spaceSyncComponentIndex(spaceImportComponents(previous))
	newCatalog := spaceSyncComponentIndex(spaceImportComponents(proposed))
	changes := []ProjectDefinitionPublishChange{}
	changed := make(map[SpaceDefinitionRef]bool)
	recordChange := func(component spaceImportComponent, action string) {
		changed[component.Ref] = true
		kind := component.Ref.Kind
		switch kind {
		case spaceDefinitionNodeResource:
			kind = "node_resource"
		case spaceDefinitionTaskResource:
			kind = "task_resource"
		case spaceDefinitionAggregateField:
			kind = "aggregate_field"
		}
		changes = append(changes, ProjectDefinitionPublishChange{Kind: kind, ID: component.Ref.ID, Name: component.Name, Action: action})
	}
	for ref, definition := range newCatalog {
		if old, exists := oldCatalog[ref]; !exists {
			recordChange(definition, "added")
		} else if (ref.Kind == spaceDefinitionField && ambiguousFields[ref.ID]) || !sameDefinition(old.Definition, definition.Definition) {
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

func collectProjectDefinitionImpact(catalog map[SpaceDefinitionRef]spaceImportComponent, changed map[SpaceDefinitionRef]bool,
	types, taskResources map[string]bool,
) {
	dependents := make(map[SpaceDefinitionRef][]SpaceDefinitionRef)
	for ref, component := range catalog {
		for _, dependency := range component.Dependencies {
			dependents[dependency] = append(dependents[dependency], ref)
		}
	}
	pending := slices.Collect(maps.Keys(changed))
	seen := make(map[SpaceDefinitionRef]bool)
	for i := 0; i < len(pending); i++ {
		ref := pending[i]
		if seen[ref] {
			continue
		}
		seen[ref] = true
		switch value := catalog[ref].Definition.(type) {
		case SpaceType:
			types[value.ID] = true
			// Reaching a consuming type does not change that type's own definition.
			if !changed[ref] {
				continue
			}
		case SpaceForm:
			types[value.TypeID] = true
		case Relation:
			if changed[ref] {
				types[value.SourceTypeID], types[value.TargetTypeID] = true, true
			}
		case SpaceRollup:
			types[value.SourceTypeID] = true
		case SpaceTaskResource:
			types[value.TypeID], taskResources[value.ID] = true, true
		}
		pending = append(pending, dependents[ref]...)
	}
}
