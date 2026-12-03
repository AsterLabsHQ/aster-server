package store

import "slices"

func withoutPlanDeliverableGeneration(plan *ProjectPlanDeliverables) *ProjectPlanDeliverables {
	if plan == nil || len(plan.Generate) == 0 {
		return plan
	}
	if len(plan.FieldIDs) == 0 && len(plan.Relations) == 0 {
		return nil
	}
	projected := *plan
	projected.Generate = nil
	return &projected
}

func withoutNodeDeliverableGeneration(flow *ProjectNodeFlow) *ProjectNodeFlow {
	if flow == nil || !slices.ContainsFunc(flow.Nodes, func(node ProjectWorkflowNode) bool {
		return node.PlanDeliverables != nil && len(node.PlanDeliverables.Generate) > 0
	}) {
		return flow
	}
	projected := *flow
	projected.Nodes = slices.Clone(flow.Nodes)
	for i := range projected.Nodes {
		node := &projected.Nodes[i]
		node.PlanDeliverables = withoutPlanDeliverableGeneration(node.PlanDeliverables)
	}
	return &projected
}

// projectRuntimeDefinition narrows a definition to the given visible types and what they use.
func projectRuntimeDefinition(definition *ProjectDefinition, types []Type) *ProjectDefinition {
	visibleTypes := indexBy(types, func(kind Type) string { return kind.ID })
	var selectedTypes []ProjectWorkItemType
	fields, roles, workflows, transitionForms := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, kind := range definition.Types {
		if _, ok := visibleTypes[kind.ID]; !ok {
			continue
		}
		selectedTypes = append(selectedTypes, kind)
		for _, binding := range kind.FieldBindings {
			fields[binding.FieldID] = true
		}
		for _, role := range kind.RoleIDs {
			roles[role] = true
		}
		for _, workflow := range kind.WorkflowIDs {
			workflows[workflow] = true
		}
	}
	projection := *definition
	config := &projection
	config.Types = sliceOrEmpty(selectedTypes)
	config.Fields = filterReleaseItems(config.Fields, func(field ProjectField) bool { return fields[field.ID] })
	config.Roles = filterReleaseItems(config.Roles, func(role ProjectRoleDefinition) bool { return roles[role.ID] })
	config.Workflows = filterReleaseItems(config.Workflows, func(workflow ProjectWorkflow) bool { return workflows[workflow.ID] })
	for _, workflow := range config.Workflows {
		for _, edge := range workflow.Transitions {
			transitionForms[edge.FormID] = true
		}
		if workflow.NodeFlow != nil {
			for _, node := range workflow.NodeFlow.Nodes {
				transitionForms[node.FormID] = true
			}
		}
	}
	config.Forms = filterReleaseItems(config.Forms, func(form ProjectForm) bool {
		_, bound := visibleTypes[form.TypeID]
		return bound && (form.Context != "transition" || transitionForms[form.ID])
	})
	config.Relations = filterReleaseItems(config.Relations, func(relation Relation) bool {
		return visibleTypes[relation.SourceTypeID].ID != "" && visibleTypes[relation.TargetTypeID].ID != ""
	})
	if len(config.HierarchyTrees) > 0 {
		visibleRelations := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
		config.HierarchyTrees = filterReleaseItems(config.HierarchyTrees, func(tree ProjectHierarchyTree) bool {
			if visibleTypes[tree.RootTypeID].ID == "" {
				return false
			}
			return !slices.ContainsFunc(tree.Levels, func(level ProjectHierarchyTreeLevel) bool {
				return visibleTypes[level.TypeID].ID == "" ||
					(level.RelationID != "" && !visibleRelations[level.RelationID].Hierarchy)
			})
		})
	}
	if len(config.Rollups) > 0 {
		typesByID := indexBy(config.Types, func(kind ProjectWorkItemType) string { return kind.ID })
		relationsByID := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
		config.Rollups = filterReleaseItems(config.Rollups, func(rollup ProjectRollup) bool {
			_, err := rollupTerminalTypes(rollup, typesByID, relationsByID)
			return err == nil
		})
	}
	return &projection
}

func filterReleaseItems[T any](items []T, visible func(T) bool) []T {
	filtered := make([]T, 0, len(items))
	for _, item := range items {
		if visible(item) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}
