package configengine

import (
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

const (
	projectDefinitionType           = "type"
	projectDefinitionField          = "field"
	projectDefinitionRole           = "role"
	projectDefinitionWorkflow       = "workflow"
	projectDefinitionForm           = "form"
	projectDefinitionRelation       = "relation"
	projectDefinitionHierarchyTree  = "hierarchyTree"
	projectDefinitionRollup         = "rollup"
	projectDefinitionAggregateField = "aggregateField"
	projectDefinitionNodeResource   = "nodeResource"
	projectDefinitionTaskResource   = "taskResource"
	projectDefinitionReviewElement  = "reviewElement"
)

type projectImportComponent struct {
	Ref          ProjectTemplateImportReference
	Key          string
	Name         string
	Definition   any
	Dependencies []ProjectTemplateImportReference
}

func projectImportComponents(config ProjectDefinition) []projectImportComponent {
	result := make([]projectImportComponent, 0, len(config.Types)+len(config.Fields)+len(config.Roles)+
		len(config.Workflows)+len(config.Forms)+len(config.Relations)+len(config.Rollups)+len(config.AggregateFields)+
		len(config.NodeResources)+len(config.TaskResources)+len(config.ReviewElements)+len(config.HierarchyTrees))
	record := func(kind, id, key, name string, definition any) {
		component := projectImportComponent{Ref: ProjectTemplateImportReference{Kind: kind, ID: id}, Definition: definition}
		result = append(result, rewriteProjectImportComponent(component, nil, key, name))
	}
	for _, kind := range config.Types {
		record(projectDefinitionType, kind.ID, kind.Key, kind.Name, kind)
	}
	for _, field := range config.Fields {
		record(projectDefinitionField, field.ID, field.Key, field.Name, field)
	}
	for _, role := range config.Roles {
		record(projectDefinitionRole, role.ID, role.Key, role.Name, role)
	}
	for _, workflow := range config.Workflows {
		record(projectDefinitionWorkflow, workflow.ID, workflow.Key, workflow.Name, workflow)
	}
	for _, form := range config.Forms {
		record(projectDefinitionForm, form.ID, form.Key, form.Name, form)
	}
	for _, relation := range config.Relations {
		record(projectDefinitionRelation, relation.ID, "", relation.Name, relation)
	}
	for _, tree := range config.HierarchyTrees {
		record(projectDefinitionHierarchyTree, tree.ID, "", tree.Name, tree)
	}
	for _, rollup := range config.Rollups {
		record(projectDefinitionRollup, rollup.ID, "", rollup.Name, rollup)
	}
	for _, field := range config.AggregateFields {
		record(projectDefinitionAggregateField, field.ID, field.Key, field.Name, field)
	}
	for _, resource := range config.NodeResources {
		record(projectDefinitionNodeResource, resource.ID, resource.Key, resource.Name, resource)
	}
	for _, resource := range config.TaskResources {
		record(projectDefinitionTaskResource, resource.ID, resource.Key, resource.Name, resource)
	}
	for _, element := range config.ReviewElements {
		record(projectDefinitionReviewElement, element.Key, element.Key, element.Title, element)
	}
	return result
}

func rewriteProjectImportComponent(component projectImportComponent, ids map[ProjectTemplateImportReference]string, key, name string) projectImportComponent {
	result := projectImportComponent{Ref: component.Ref, Key: key, Name: name}
	if id, mapped := ids[result.Ref]; mapped {
		result.Ref.ID = id
	}
	seen := make(map[ProjectTemplateImportReference]bool)
	rewrite := func(kind, id string) string {
		if id == "" {
			return ""
		}
		ref := ProjectTemplateImportReference{Kind: kind, ID: id}
		if target, mapped := ids[ref]; mapped {
			ref.ID = target
		}
		if !seen[ref] {
			seen[ref] = true
			result.Dependencies = append(result.Dependencies, ref)
		}
		return ref.ID
	}
	result.Definition = rewriteProjectImportDefinition(component.Definition, result.Ref.ID, key, name, rewrite)
	return result
}

// Visit dependencies and rewrite them in the same typed walk. IDs for options, workflow
// statuses and nodes, and tenant permission groups belong to scopes that are preserved.
func rewriteProjectImportDefinition(definition any, id, key, name string, rewrite func(kind, id string) string) any {
	roles := func(values []string) []string {
		return rewriteProjectImportReferences(values, projectDefinitionRole, rewrite)
	}
	switch value := definition.(type) {
	case ProjectWorkItemType:
		value.ID, value.Key, value.Name = id, key, name
		value.ReadGroupIDs = slices.Clone(value.ReadGroupIDs)
		value.VisibilityRules = CloneWorkItemVisibilityRules(value.VisibilityRules)
		for i := range value.VisibilityRules {
			rule := &value.VisibilityRules[i]
			for j := range rule.Conditions {
				condition := &rule.Conditions[j]
				condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
			}
			for j := range rule.RelatedParticipants {
				selector := &rule.RelatedParticipants[j]
				selector.RelationID = rewrite(projectDefinitionRelation, selector.RelationID)
				selector.RoleIDs = roles(selector.RoleIDs)
				slices.Sort(selector.RoleIDs)
			}
			for j := range rule.ManagersOf {
				selector := &rule.ManagersOf[j]
				selector.RoleID = rewrite(projectDefinitionRole, selector.RoleID)
			}
		}
		value.RoleIDs = roles(value.RoleIDs)
		value.WorkflowIDs = rewriteProjectImportReferences(value.WorkflowIDs, projectDefinitionWorkflow, rewrite)
		value.DefaultWorkflowID = rewrite(projectDefinitionWorkflow, value.DefaultWorkflowID)
		value.WorkflowSelectionRules = RewriteWorkflowSelectionRules(value.WorkflowSelectionRules, rewrite)
		value.RoleDefaultRules = RewriteRoleDefaultRules(value.RoleDefaultRules, rewrite)
		value.RoleDefaultBusinessLineModes = RewriteRoleDefaultBusinessLineModes(value.RoleDefaultBusinessLineModes, rewrite)
		value.RoleAppearancePolicies = RewriteRoleAppearancePolicies(value.RoleAppearancePolicies, rewrite)
		value.CrossSpaceFields = RewriteProjectCrossSpaceFields(value.CrossSpaceFields, rewrite)
		value.PlanDeliverables = RewriteProjectPlanDeliverables(value.PlanDeliverables, rewrite)
		value.BusinessLineForm = RewriteProjectBusinessLineForm(value.BusinessLineForm, rewrite)
		value.CreateFormID = rewrite(projectDefinitionForm, value.CreateFormID)
		value.DetailFormID = rewrite(projectDefinitionForm, value.DetailFormID)
		value.DetailMetricCharts = rewriteProjectDetailMetricCharts(value.DetailMetricCharts, rewrite)
		if value.Baseline != nil {
			policy := *value.Baseline
			policy.EditorRoleIDs = roles(policy.EditorRoleIDs)
			slices.Sort(policy.EditorRoleIDs)
			value.Baseline = &policy
		}
		value.TerminationReasons = CloneTerminationReasons(value.TerminationReasons)
		if value.Sprint != nil {
			sprint := CloneSprintSettings(value.Sprint)
			sprint.ItemRelationIDs = rewriteProjectImportReferences(sprint.ItemRelationIDs, projectDefinitionRelation, rewrite)
			value.Sprint = sprint
		}
		value.DetailFormVariants = slices.Clone(value.DetailFormVariants)
		for i := range value.DetailFormVariants {
			variant := &value.DetailFormVariants[i]
			variant.FormID = rewrite(projectDefinitionForm, variant.FormID)
			variant.RoleIDs = roles(variant.RoleIDs)
		}
		value.FieldBindings = slices.Clone(value.FieldBindings)
		for i := range value.FieldBindings {
			binding := &value.FieldBindings[i]
			binding.FieldID = rewrite(projectDefinitionField, binding.FieldID)
			binding.DefaultValue = slices.Clone(binding.DefaultValue)
			binding.ReadRoleIDs = roles(binding.ReadRoleIDs)
			binding.WriteRoleIDs = roles(binding.WriteRoleIDs)
			slices.Sort(binding.ReadRoleIDs)
			slices.Sort(binding.WriteRoleIDs)
			binding.ReadGroupIDs = slices.Clone(binding.ReadGroupIDs)
			binding.WriteGroupIDs = slices.Clone(binding.WriteGroupIDs)
		}
		if value.OverallSchedule != nil {
			schedule := CloneWorkItemOverallSchedule(value.OverallSchedule)
			schedule.DateRangeFieldID = rewrite(projectDefinitionField, schedule.DateRangeFieldID)
			schedule.EstimateFieldID = rewrite(projectDefinitionField, schedule.EstimateFieldID)
			schedule.RoleIDs = roles(schedule.RoleIDs)
			slices.Sort(schedule.RoleIDs)
			value.OverallSchedule = schedule
		}
		if value.ActionPolicy != nil {
			policy := *value.ActionPolicy
			for _, rule := range policy.RuleSlots() {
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
	case ProjectField:
		value.ID, value.Key, value.Name = id, key, name
		value.Options = slices.Clone(value.Options)
		value.HelpLinks = slices.Clone(value.HelpLinks)
		value.Children = CloneCompoundChildren(value.Children)
		value.NumberFormat = configmodel.CloneNumberFormat(value.NumberFormat)
		value.Formula = cloneFieldFormulaWithReferences(value.Formula,
			func(id string) string { return rewrite(projectDefinitionField, id) },
			func(id string) string { return rewrite(projectDefinitionRollup, id) })
		return value
	case ProjectAggregateField:
		value.ID, value.Key, value.Name = id, key, name
		value.Mappings = slices.Clone(value.Mappings)
		for i := range value.Mappings {
			mapping := &value.Mappings[i]
			mapping.TypeID = rewrite(projectDefinitionType, mapping.TypeID)
			mapping.FieldID = rewrite(projectDefinitionField, mapping.FieldID)
			mapping.AnchorTypeID = rewrite(projectDefinitionType, mapping.AnchorTypeID)
		}
		return value
	case ProjectRoleDefinition:
		value.ID, value.Key, value.Name = id, key, name
		return value
	case ProjectNodeResource:
		value.ID, value.Key, value.Name = id, key, name
		value.RoleIDs = roles(value.RoleIDs)
		value.FormID = rewrite(projectDefinitionForm, value.FormID)
		value.BaseDurationWorkdays = cloneNodeBaseDuration(value.BaseDurationWorkdays)
		value.Conclusion = CloneProjectNodeConclusion(value.Conclusion)
		value.PlanDeliverables = RewriteProjectPlanDeliverables(value.PlanDeliverables, rewrite)
		return value
	case ProjectReviewElementDefinition:
		value.Key, value.Title = id, name
		return RewriteProjectReviewElement(value, rewrite)
	case ProjectTaskResource:
		value.ID, value.Key, value.Name = id, key, name
		value.TypeID = rewrite(projectDefinitionType, value.TypeID)
		value.WorkflowID = rewrite(projectDefinitionWorkflow, value.WorkflowID)
		value.Values = rewriteImportedTemplateFieldValues(value.Values, rewrite)
		value.InputFieldIDs = rewriteProjectImportReferences(value.InputFieldIDs, projectDefinitionField, rewrite)
		if value.EstimateMinutes != nil {
			minutes := *value.EstimateMinutes
			value.EstimateMinutes = &minutes
		}
		return value
	case ProjectWorkflow:
		value.ID, value.Key, value.Name = id, key, name
		value.Statuses = slices.Clone(value.Statuses)
		value.Transitions = slices.Clone(value.Transitions)
		for i := range value.Transitions {
			transition := &value.Transitions[i]
			transition.RoleIDs = roles(transition.RoleIDs)
			transition.FormID = rewrite(projectDefinitionForm, transition.FormID)
		}
		if value.NodeFlow != nil {
			value.NodeFlow = rewriteProjectImportNodeFlow(*value.NodeFlow, rewrite, roles)
		}
		return value
	case ProjectForm:
		value.ID, value.Key, value.Name = id, key, name
		value.TypeID = rewrite(projectDefinitionType, value.TypeID)
		value.RequiredRoleIDs = roles(value.RequiredRoleIDs)
		value.Fields = slices.Clone(value.Fields)
		for i := range value.Fields {
			field := &value.Fields[i]
			field.FieldID = rewrite(projectDefinitionField, field.FieldID)
			for _, slot := range projectFormConditionSlots(field) {
				if *slot == nil {
					continue
				}
				condition := **slot
				condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
				condition.Equals = slices.Clone(condition.Equals)
				*slot = &condition
			}
		}
		if layout := CloneProjectDetailLayout(value.DetailLayout); layout != nil {
			for i := range layout.Tabs {
				tab := &layout.Tabs[i]
				for j := range tab.Groups {
					group := &tab.Groups[j]
					for k, fieldID := range group.FieldIDs {
						group.FieldIDs[k] = rewrite(projectDefinitionField, fieldID)
					}
				}
				for j := range tab.RelatedViews {
					view := &tab.RelatedViews[j]
					view.Tree = RewriteProjectTreeViewSettings(view.Tree, rewrite)
					for k := range view.NameTemplate {
						part := &view.NameTemplate[k]
						if part.FieldID != "" {
							part.FieldID = rewrite(projectDefinitionField, part.FieldID)
						}
					}
					if collaborators := view.Collaborators; collaborators != nil {
						collaborators.RoleIDs = roles(collaborators.RoleIDs)
						slices.Sort(collaborators.RoleIDs)
					}
					view.DefaultOperations = cloneRelatedViewDefaultOperations(view.DefaultOperations, func(columnID string) string {
						if slices.ContainsFunc(view.Columns, func(column ProjectRelatedViewColumn) bool {
							return column.Kind == "aggregate" && column.AggregateFieldID == columnID
						}) {
							return rewrite(projectDefinitionAggregateField, columnID)
						}
						return columnID
					})
					for k := range view.Sources {
						source := &view.Sources[k]
						if source.CrossSpaceFieldID != "" {
							VisitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *CrossSpaceRelatedViewFilter) {
								filter.AnchorFieldID = rewrite(projectDefinitionField, filter.AnchorFieldID)
							})
							continue
						}
						source.TypeID = rewrite(projectDefinitionType, source.TypeID)
						source.RelationID = rewrite(projectDefinitionRelation, source.RelationID)
						source.WorkflowIDs = rewriteProjectImportReferences(source.WorkflowIDs, projectDefinitionWorkflow, rewrite)
						slices.Sort(source.WorkflowIDs)
						source.Filter = CloneRecordFilter(source.Filter, func(id string) string { return rewrite(projectDefinitionField, id) })
					}
					for k := range view.Columns {
						column := &view.Columns[k]
						column.AggregateFieldID = rewrite(projectDefinitionAggregateField, column.AggregateFieldID)
						for l := range column.Mappings {
							mapping := &column.Mappings[l]
							mapping.FieldID = rewrite(projectDefinitionField, mapping.FieldID)
						}
					}
				}
			}
			value.DetailLayout = layout
		}
		return value
	case Relation:
		value.ID, value.Name = id, name
		value.SourceTypeID = rewrite(projectDefinitionType, value.SourceTypeID)
		value.TargetTypeID = rewrite(projectDefinitionType, value.TargetTypeID)
		value.TargetFieldID = rewrite(projectDefinitionField, value.TargetFieldID)
		if value.SourceMax != nil {
			limit := *value.SourceMax
			value.SourceMax = &limit
		}
		if value.TargetMax != nil {
			limit := *value.TargetMax
			value.TargetMax = &limit
		}
		return value
	case ProjectHierarchyTree:
		value.ID, value.Name = id, name
		value.RootTypeID = rewrite(projectDefinitionType, value.RootTypeID)
		value.Levels = slices.Clone(value.Levels)
		for i := range value.Levels {
			level := &value.Levels[i]
			level.TypeID = rewrite(projectDefinitionType, level.TypeID)
			level.RelationID = rewrite(projectDefinitionRelation, level.RelationID)
		}
		return value
	case ProjectRollup:
		value.ID, value.Name = id, name
		value.SourceTypeID = rewrite(projectDefinitionType, value.SourceTypeID)
		value.FieldID = rewrite(projectDefinitionField, value.FieldID)
		value.Path = slices.Clone(value.Path)
		for i := range value.Path {
			hop := &value.Path[i]
			hop.RelationID = rewrite(projectDefinitionRelation, hop.RelationID)
			hop.RelationIDs = rewriteProjectImportReferences(hop.RelationIDs, projectDefinitionRelation, rewrite)
			slices.Sort(hop.RelationIDs)
			hop.TypeID = rewrite(projectDefinitionType, hop.TypeID)
		}
		return value
	case Module:
		value.ID, value.Name = id, name
		value.TypeID = rewrite(projectDefinitionType, value.TypeID)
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

func rewriteProjectImportNodeFlow(flow ProjectNodeFlow, rewrite func(kind, id string) string, roles func([]string) []string) *ProjectNodeFlow {
	flow.Nodes = slices.Clone(flow.Nodes)
	for i := range flow.Nodes {
		node := &flow.Nodes[i]
		node.ResourceID = rewrite(projectDefinitionNodeResource, node.ResourceID)
		node.RoleIDs = roles(node.RoleIDs)
		node.TrimRoleIDs = roles(node.TrimRoleIDs)
		node.AssigneeDefaults = RewriteNodeAssigneeDefaults(node.AssigneeDefaults, rewrite, roles)
		node.PlanDeliverables = RewriteProjectPlanDeliverables(node.PlanDeliverables, rewrite)
		if node.Issues != nil {
			issues := *node.Issues
			issues.TypeID = rewrite(projectDefinitionType, issues.TypeID)
			issues.RelationID = rewrite(projectDefinitionRelation, issues.RelationID)
			node.Issues = &issues
		}
		node.FormID = rewrite(projectDefinitionForm, node.FormID)
		node.ReturnToNodeIDs = slices.Clone(node.ReturnToNodeIDs)
		node.BaseDurationWorkdays = cloneNodeBaseDuration(node.BaseDurationWorkdays)
		node.Conclusion = CloneProjectNodeConclusion(node.Conclusion)
	}
	flow.Edges = slices.Clone(flow.Edges)
	flow.ActivityDependencies = normalizeProjectNodeActivityDependencies(flow.ActivityDependencies)
	flow.ScheduleRules = slices.Clone(flow.ScheduleRules)
	flow.CrossProjectDateRulePresets = slices.Clone(flow.CrossProjectDateRulePresets)
	if policy := flow.PlanDraftPermissions; policy != nil {
		flow.PlanDraftPermissions = &ProjectPlanDraftPermissions{EditRoleIDs: roles(policy.EditRoleIDs), PublishRoleIDs: roles(policy.PublishRoleIDs)}
	}
	for i := range flow.Edges {
		edge := &flow.Edges[i]
		edge.ConclusionIDs = slices.Clone(edge.ConclusionIDs)
		if edge.Condition != nil {
			condition := *edge.Condition
			condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
			condition.Equals = slices.Clone(condition.Equals)
			edge.Condition = &condition
		}
	}
	return &flow
}

func rewriteProjectImportReferences(ids []string, kind string, rewrite func(kind, id string) string) []string {
	result := slices.Clone(ids)
	for i, id := range result {
		result[i] = rewrite(kind, id)
	}
	return result
}

func rewriteProjectDetailMetricCharts(charts []ProjectDetailMetricChart, rewrite func(kind, id string) string) []ProjectDetailMetricChart {
	result := slices.Clone(charts)
	field := func(id string) string { return rewrite(projectDefinitionField, id) }
	for i := range result {
		chart := &result[i]
		chart.Source.TypeID = rewrite(projectDefinitionType, chart.Source.TypeID)
		chart.Source.RelationID = rewrite(projectDefinitionRelation, chart.Source.RelationID)
		chart.Source.WorkflowID = rewrite(projectDefinitionWorkflow, chart.Source.WorkflowID)
		query := &chart.Query
		query.Filter = CloneRecordFilter(query.Filter, field)
		if query.Dimension != nil {
			dimension := *query.Dimension
			dimension.ColumnID = field(dimension.ColumnID)
			query.Dimension = &dimension
		}
		query.Dimensions = slices.Clone(query.Dimensions)
		for j := range query.Dimensions {
			query.Dimensions[j].ColumnID = field(query.Dimensions[j].ColumnID)
		}
		query.Measures = slices.Clone(query.Measures)
		for j := range query.Measures {
			measure := &query.Measures[j]
			measure.ColumnID = field(measure.ColumnID)
			measure.Filter = CloneRecordFilter(measure.Filter, field)
			if measure.Formula != nil {
				formula := *measure.Formula
				for _, operand := range []*PanoramaMetricFormulaOperand{&formula.Left, &formula.Right} {
					if operand.Value != nil {
						constant := *operand.Value
						operand.Value = &constant
					}
				}
				measure.Formula = &formula
			}
		}
		chart.Display = CloneMetricChartDisplay(chart.Display)
	}
	return result
}

func appendProjectImportComponent(config *ProjectDefinition, component projectImportComponent) {
	switch value := component.Definition.(type) {
	case ProjectWorkItemType:
		config.Types = append(config.Types, value)
	case ProjectField:
		config.Fields = append(config.Fields, value)
	case ProjectRoleDefinition:
		config.Roles = append(config.Roles, value)
	case ProjectWorkflow:
		config.Workflows = append(config.Workflows, value)
	case ProjectForm:
		config.Forms = append(config.Forms, value)
	case Relation:
		config.Relations = append(config.Relations, value)
	case ProjectHierarchyTree:
		config.HierarchyTrees = append(config.HierarchyTrees, value)
	case ProjectRollup:
		config.Rollups = append(config.Rollups, value)
	case ProjectAggregateField:
		config.AggregateFields = append(config.AggregateFields, value)
	case ProjectNodeResource:
		config.NodeResources = append(config.NodeResources, value)
	case ProjectTaskResource:
		config.TaskResources = append(config.TaskResources, value)
	case ProjectReviewElementDefinition:
		config.ReviewElements = append(config.ReviewElements, value)
	default:
		panic("unexpected project definition type")
	}
}

func definitionComponentIndex(components []projectImportComponent) map[ProjectTemplateImportReference]projectImportComponent {
	index := make(map[ProjectTemplateImportReference]projectImportComponent, len(components))
	for _, component := range components {
		index[component.Ref] = component
	}
	return index
}
