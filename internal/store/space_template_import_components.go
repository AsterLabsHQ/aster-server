package store

import "slices"

const (
	spaceDefinitionType           = "type"
	spaceDefinitionField          = "field"
	spaceDefinitionRole           = "role"
	spaceDefinitionWorkflow       = "workflow"
	spaceDefinitionForm           = "form"
	spaceDefinitionRelation       = "relation"
	spaceDefinitionRollup         = "rollup"
	spaceDefinitionAggregateField = "aggregateField"
	spaceDefinitionNodeResource   = "nodeResource"
	spaceDefinitionTaskResource   = "taskResource"
)

type SpaceDefinitionRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type spaceImportComponent struct {
	Ref          SpaceDefinitionRef
	Key          string
	Name         string
	Definition   any
	Dependencies []SpaceDefinitionRef
}

func spaceImportComponents(config SpaceConfiguration) []spaceImportComponent {
	result := make([]spaceImportComponent, 0, len(config.Types)+len(config.Fields)+len(config.Roles)+
		len(config.Workflows)+len(config.Forms)+len(config.Relations)+len(config.Rollups)+len(config.AggregateFields)+
		len(config.NodeResources)+len(config.TaskResources))
	record := func(kind, id, key, name string, definition any) {
		component := spaceImportComponent{Ref: SpaceDefinitionRef{Kind: kind, ID: id}, Definition: definition}
		result = append(result, rewriteSpaceImportComponent(component, nil, key, name))
	}
	for _, kind := range config.Types {
		record(spaceDefinitionType, kind.ID, kind.Key, kind.Name, kind)
	}
	for _, field := range config.Fields {
		record(spaceDefinitionField, field.ID, field.Key, field.Name, field)
	}
	for _, role := range config.Roles {
		record(spaceDefinitionRole, role.ID, role.Key, role.Name, role)
	}
	for _, workflow := range config.Workflows {
		record(spaceDefinitionWorkflow, workflow.ID, workflow.Key, workflow.Name, workflow)
	}
	for _, form := range config.Forms {
		record(spaceDefinitionForm, form.ID, form.Key, form.Name, form)
	}
	for _, relation := range config.Relations {
		record(spaceDefinitionRelation, relation.ID, "", relation.Name, relation)
	}
	for _, rollup := range config.Rollups {
		record(spaceDefinitionRollup, rollup.ID, "", rollup.Name, rollup)
	}
	for _, field := range config.AggregateFields {
		record(spaceDefinitionAggregateField, field.ID, field.Key, field.Name, field)
	}
	for _, resource := range config.NodeResources {
		record(spaceDefinitionNodeResource, resource.ID, resource.Key, resource.Name, resource)
	}
	for _, resource := range config.TaskResources {
		record(spaceDefinitionTaskResource, resource.ID, resource.Key, resource.Name, resource)
	}
	return result
}

func rewriteSpaceImportComponent(component spaceImportComponent, ids map[SpaceDefinitionRef]string, key, name string) spaceImportComponent {
	result := spaceImportComponent{Ref: component.Ref, Key: key, Name: name}
	if id, mapped := ids[result.Ref]; mapped {
		result.Ref.ID = id
	}
	seen := make(map[SpaceDefinitionRef]bool)
	rewrite := func(kind, id string) string {
		if id == "" {
			return ""
		}
		ref := SpaceDefinitionRef{Kind: kind, ID: id}
		if target, mapped := ids[ref]; mapped {
			ref.ID = target
		}
		if !seen[ref] {
			seen[ref] = true
			result.Dependencies = append(result.Dependencies, ref)
		}
		return ref.ID
	}
	result.Definition = rewriteSpaceImportDefinition(component.Definition, result.Ref.ID, key, name, rewrite)
	return result
}

// Visit dependencies and rewrite them in the same typed walk. IDs for options, workflow
// statuses and nodes, and tenant permission groups belong to scopes that are preserved.
func rewriteSpaceImportDefinition(definition any, id, key, name string, rewrite func(kind, id string) string) any {
	roles := func(values []string) []string {
		return rewriteSpaceImportReferences(values, spaceDefinitionRole, rewrite)
	}
	switch value := definition.(type) {
	case SpaceType:
		value.ID, value.Key, value.Name = id, key, name
		value.ReadGroupIDs = slices.Clone(value.ReadGroupIDs)
		value.VisibilityRules = cloneWorkItemVisibilityRules(value.VisibilityRules)
		for i := range value.VisibilityRules {
			rule := &value.VisibilityRules[i]
			for j := range rule.Conditions {
				condition := &rule.Conditions[j]
				condition.FieldID = rewrite(spaceDefinitionField, condition.FieldID)
			}
			for j := range rule.RelatedParticipants {
				selector := &rule.RelatedParticipants[j]
				selector.RelationID = rewrite(spaceDefinitionRelation, selector.RelationID)
				selector.RoleIDs = roles(selector.RoleIDs)
				slices.Sort(selector.RoleIDs)
			}
			for j := range rule.ManagersOf {
				selector := &rule.ManagersOf[j]
				selector.RoleID = rewrite(spaceDefinitionRole, selector.RoleID)
			}
		}
		value.RoleIDs = roles(value.RoleIDs)
		value.WorkflowIDs = rewriteSpaceImportReferences(value.WorkflowIDs, spaceDefinitionWorkflow, rewrite)
		value.DefaultWorkflowID = rewrite(spaceDefinitionWorkflow, value.DefaultWorkflowID)
		value.WorkflowSelectionRules = rewriteWorkflowSelectionRules(value.WorkflowSelectionRules, rewrite)
		value.RoleDefaultRules = rewriteRoleDefaultRules(value.RoleDefaultRules, rewrite)
		value.RoleDefaultBusinessLineModes = rewriteRoleDefaultBusinessLineModes(value.RoleDefaultBusinessLineModes, rewrite)
		value.RoleAppearancePolicies = rewriteRoleAppearancePolicies(value.RoleAppearancePolicies, rewrite)
		value.CrossSpaceFields = rewriteSpaceCrossSpaceFields(value.CrossSpaceFields, rewrite)
		value.PlanDeliverables = rewriteSpacePlanDeliverables(value.PlanDeliverables, rewrite)
		value.BusinessLineForm = rewriteSpaceBusinessLineForm(value.BusinessLineForm, rewrite)
		value.CreateFormID = rewrite(spaceDefinitionForm, value.CreateFormID)
		value.DetailFormID = rewrite(spaceDefinitionForm, value.DetailFormID)
		value.DetailFormVariants = slices.Clone(value.DetailFormVariants)
		for i := range value.DetailFormVariants {
			variant := &value.DetailFormVariants[i]
			variant.FormID = rewrite(spaceDefinitionForm, variant.FormID)
			variant.RoleIDs = roles(variant.RoleIDs)
		}
		value.FieldBindings = slices.Clone(value.FieldBindings)
		for i := range value.FieldBindings {
			binding := &value.FieldBindings[i]
			binding.FieldID = rewrite(spaceDefinitionField, binding.FieldID)
			binding.DefaultValue = slices.Clone(binding.DefaultValue)
			binding.ReadRoleIDs = roles(binding.ReadRoleIDs)
			binding.WriteRoleIDs = roles(binding.WriteRoleIDs)
			slices.Sort(binding.ReadRoleIDs)
			slices.Sort(binding.WriteRoleIDs)
			binding.ReadGroupIDs = slices.Clone(binding.ReadGroupIDs)
			binding.WriteGroupIDs = slices.Clone(binding.WriteGroupIDs)
		}
		if value.OverallSchedule != nil {
			schedule := cloneWorkItemOverallSchedule(value.OverallSchedule)
			schedule.DateRangeFieldID = rewrite(spaceDefinitionField, schedule.DateRangeFieldID)
			schedule.EstimateFieldID = rewrite(spaceDefinitionField, schedule.EstimateFieldID)
			schedule.RoleIDs = roles(schedule.RoleIDs)
			slices.Sort(schedule.RoleIDs)
			value.OverallSchedule = schedule
		}
		if value.ActionPolicy != nil {
			policy := *value.ActionPolicy
			for _, rule := range policy.ruleSlots() {
				if *rule != nil {
					next := **rule
					next.RoleIDs = roles(next.RoleIDs)
					next.GroupIDs = slices.Clone(next.GroupIDs)
					*rule = &next
				}
			}
			value.ActionPolicy = &policy
		}
		return value
	case SpaceField:
		value.ID, value.Key, value.Name = id, key, name
		value.Options = slices.Clone(value.Options)
		value.HelpLinks = slices.Clone(value.HelpLinks)
		value.Children = cloneCompoundChildren(value.Children)
		value.Formula = cloneFieldFormulaWithReferences(value.Formula,
			func(id string) string { return rewrite(spaceDefinitionField, id) },
			func(id string) string { return rewrite(spaceDefinitionRollup, id) })
		return value
	case SpaceAggregateField:
		value.ID, value.Key, value.Name = id, key, name
		value.Mappings = slices.Clone(value.Mappings)
		for i := range value.Mappings {
			mapping := &value.Mappings[i]
			mapping.TypeID = rewrite(spaceDefinitionType, mapping.TypeID)
			mapping.FieldID = rewrite(spaceDefinitionField, mapping.FieldID)
			mapping.AnchorTypeID = rewrite(spaceDefinitionType, mapping.AnchorTypeID)
		}
		return value
	case SpaceRole:
		value.ID, value.Key, value.Name = id, key, name
		return value
	case SpaceNodeResource:
		value.ID, value.Key, value.Name = id, key, name
		value.RoleIDs = roles(value.RoleIDs)
		value.FormID = rewrite(spaceDefinitionForm, value.FormID)
		value.BaseDurationWorkdays = cloneNodeBaseDuration(value.BaseDurationWorkdays)
		value.Conclusion = cloneSpaceNodeConclusion(value.Conclusion)
		return value
	case SpaceTaskResource:
		value.ID, value.Key, value.Name = id, key, name
		value.TypeID = rewrite(spaceDefinitionType, value.TypeID)
		value.WorkflowID = rewrite(spaceDefinitionWorkflow, value.WorkflowID)
		value.Values = rewriteImportedTemplateFieldValues(value.Values, rewrite)
		value.InputFieldIDs = rewriteSpaceImportReferences(value.InputFieldIDs, spaceDefinitionField, rewrite)
		if value.EstimateMinutes != nil {
			minutes := *value.EstimateMinutes
			value.EstimateMinutes = &minutes
		}
		return value
	case SpaceWorkflow:
		value.ID, value.Key, value.Name = id, key, name
		value.Statuses = slices.Clone(value.Statuses)
		value.Transitions = slices.Clone(value.Transitions)
		for i := range value.Transitions {
			transition := &value.Transitions[i]
			transition.RoleIDs = roles(transition.RoleIDs)
			transition.FormID = rewrite(spaceDefinitionForm, transition.FormID)
		}
		if value.NodeFlow != nil {
			value.NodeFlow = rewriteSpaceImportNodeFlow(*value.NodeFlow, rewrite, roles)
		}
		return value
	case SpaceForm:
		value.ID, value.Key, value.Name = id, key, name
		value.TypeID = rewrite(spaceDefinitionType, value.TypeID)
		value.RequiredRoleIDs = roles(value.RequiredRoleIDs)
		value.Fields = slices.Clone(value.Fields)
		for i := range value.Fields {
			field := &value.Fields[i]
			field.FieldID = rewrite(spaceDefinitionField, field.FieldID)
			if field.RequiredWhen != nil {
				condition := *field.RequiredWhen
				condition.FieldID = rewrite(spaceDefinitionField, condition.FieldID)
				condition.Equals = slices.Clone(condition.Equals)
				field.RequiredWhen = &condition
			}
		}
		if layout := value.DetailLayout.clone(); layout != nil {
			for i := range layout.Tabs {
				tab := &layout.Tabs[i]
				for j := range tab.Groups {
					group := &tab.Groups[j]
					for k, fieldID := range group.FieldIDs {
						group.FieldIDs[k] = rewrite(spaceDefinitionField, fieldID)
					}
				}
				for j := range tab.RelatedViews {
					view := &tab.RelatedViews[j]
					for k := range view.NameTemplate {
						part := &view.NameTemplate[k]
						if part.FieldID != "" {
							part.FieldID = rewrite(spaceDefinitionField, part.FieldID)
						}
					}
					if collaborators := view.Collaborators; collaborators != nil {
						collaborators.RoleIDs = roles(collaborators.RoleIDs)
						slices.Sort(collaborators.RoleIDs)
					}
					view.DefaultOperations = cloneRelatedViewDefaultOperations(view.DefaultOperations, func(columnID string) string {
						if slices.ContainsFunc(view.Columns, func(column SpaceRelatedViewColumn) bool {
							return column.Kind == "aggregate" && column.AggregateFieldID == columnID
						}) {
							return rewrite(spaceDefinitionAggregateField, columnID)
						}
						return columnID
					})
					for k := range view.Sources {
						source := &view.Sources[k]
						if source.CrossSpaceFieldID != "" {
							visitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *CrossSpaceRelatedViewFilter) {
								filter.AnchorFieldID = rewrite(spaceDefinitionField, filter.AnchorFieldID)
							})
							continue
						}
						source.TypeID = rewrite(spaceDefinitionType, source.TypeID)
						source.RelationID = rewrite(spaceDefinitionRelation, source.RelationID)
						source.WorkflowIDs = rewriteSpaceImportReferences(source.WorkflowIDs, spaceDefinitionWorkflow, rewrite)
						slices.Sort(source.WorkflowIDs)
						source.Filter = cloneRecordFilter(source.Filter, func(id string) string { return rewrite(spaceDefinitionField, id) })
					}
					for k := range view.Columns {
						column := &view.Columns[k]
						column.AggregateFieldID = rewrite(spaceDefinitionAggregateField, column.AggregateFieldID)
						for l := range column.Mappings {
							mapping := &column.Mappings[l]
							mapping.FieldID = rewrite(spaceDefinitionField, mapping.FieldID)
						}
					}
				}
			}
			value.DetailLayout = layout
		}
		return value
	case Relation:
		value.ID, value.Name = id, name
		value.SourceTypeID = rewrite(spaceDefinitionType, value.SourceTypeID)
		value.TargetTypeID = rewrite(spaceDefinitionType, value.TargetTypeID)
		value.TargetFieldID = rewrite(spaceDefinitionField, value.TargetFieldID)
		if value.SourceMax != nil {
			limit := *value.SourceMax
			value.SourceMax = &limit
		}
		if value.TargetMax != nil {
			limit := *value.TargetMax
			value.TargetMax = &limit
		}
		return value
	case SpaceRollup:
		value.ID, value.Name = id, name
		value.SourceTypeID = rewrite(spaceDefinitionType, value.SourceTypeID)
		value.FieldID = rewrite(spaceDefinitionField, value.FieldID)
		value.Path = slices.Clone(value.Path)
		for i := range value.Path {
			hop := &value.Path[i]
			hop.RelationID = rewrite(spaceDefinitionRelation, hop.RelationID)
			hop.TypeID = rewrite(spaceDefinitionType, hop.TypeID)
		}
		return value
	case Module:
		value.ID, value.Name = id, name
		value.TypeID = rewrite(spaceDefinitionType, value.TypeID)
		value.DefaultViewID = rewrite(projectTemplateComponentSharedView, value.DefaultViewID)
		value.VisibleGroupIDs = slices.Clone(value.VisibleGroupIDs)
		return value
	case ProjectTemplateSharedView:
		return rewriteImportedTemplateView(value, id, name, rewrite)
	case TaskTemplate:
		return rewriteImportedTemplateTasks(value, id, name, rewrite)
	case AutomationTemplate:
		return rewriteImportedTemplateAutomation(value, id, name, rewrite)
	default:
		panic("unexpected template component type")
	}
}

func rewriteSpaceImportNodeFlow(flow SpaceNodeFlow, rewrite func(kind, id string) string, roles func([]string) []string) *SpaceNodeFlow {
	flow.Nodes = slices.Clone(flow.Nodes)
	for i := range flow.Nodes {
		node := &flow.Nodes[i]
		node.ResourceID = rewrite(spaceDefinitionNodeResource, node.ResourceID)
		node.RoleIDs = roles(node.RoleIDs)
		node.AssigneeDefaults = rewriteNodeAssigneeDefaults(node.AssigneeDefaults, rewrite, roles)
		node.PlanDeliverables = rewriteSpacePlanDeliverables(node.PlanDeliverables, rewrite)
		node.FormID = rewrite(spaceDefinitionForm, node.FormID)
		node.ReturnToNodeIDs = slices.Clone(node.ReturnToNodeIDs)
		node.BaseDurationWorkdays = cloneNodeBaseDuration(node.BaseDurationWorkdays)
		node.Conclusion = cloneSpaceNodeConclusion(node.Conclusion)
	}
	flow.Edges = slices.Clone(flow.Edges)
	flow.ActivityDependencies = normalizeSpaceNodeActivityDependencies(flow.ActivityDependencies)
	flow.ScheduleRules = slices.Clone(flow.ScheduleRules)
	flow.CrossProjectDateRulePresets = slices.Clone(flow.CrossProjectDateRulePresets)
	if policy := flow.PlanDraftPermissions; policy != nil {
		flow.PlanDraftPermissions = &SpacePlanDraftPermissions{EditRoleIDs: roles(policy.EditRoleIDs), PublishRoleIDs: roles(policy.PublishRoleIDs)}
	}
	for i := range flow.Edges {
		edge := &flow.Edges[i]
		edge.ConclusionIDs = slices.Clone(edge.ConclusionIDs)
		if edge.Condition != nil {
			condition := *edge.Condition
			condition.FieldID = rewrite(spaceDefinitionField, condition.FieldID)
			condition.Equals = slices.Clone(condition.Equals)
			edge.Condition = &condition
		}
	}
	return &flow
}

func rewriteSpaceImportReferences(ids []string, kind string, rewrite func(kind, id string) string) []string {
	result := slices.Clone(ids)
	for i, id := range result {
		result[i] = rewrite(kind, id)
	}
	return result
}

func appendSpaceImportComponent(config *SpaceConfiguration, component spaceImportComponent) {
	switch value := component.Definition.(type) {
	case SpaceType:
		config.Types = append(config.Types, value)
	case SpaceField:
		config.Fields = append(config.Fields, value)
	case SpaceRole:
		config.Roles = append(config.Roles, value)
	case SpaceWorkflow:
		config.Workflows = append(config.Workflows, value)
	case SpaceForm:
		config.Forms = append(config.Forms, value)
	case Relation:
		config.Relations = append(config.Relations, value)
	case SpaceRollup:
		config.Rollups = append(config.Rollups, value)
	case SpaceAggregateField:
		config.AggregateFields = append(config.AggregateFields, value)
	case SpaceNodeResource:
		config.NodeResources = append(config.NodeResources, value)
	case SpaceTaskResource:
		config.TaskResources = append(config.TaskResources, value)
	default:
		panic("unexpected space definition type")
	}
}

func spaceSyncComponentIndex(components []spaceImportComponent) map[SpaceDefinitionRef]spaceImportComponent {
	index := make(map[SpaceDefinitionRef]spaceImportComponent, len(components))
	for _, component := range components {
		index[component.Ref] = component
	}
	return index
}
