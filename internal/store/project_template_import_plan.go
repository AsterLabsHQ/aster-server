package store

import (
	"encoding/json"
	"maps"
	"slices"
)

const (
	projectTemplateComponentModule     = "module"
	projectTemplateComponentSharedView = "sharedView"
	projectTemplateComponentTask       = "taskTemplate"
	projectTemplateComponentAutomation = "automationTemplate"
)

func planProjectTemplateImport(source, target projectTemplateContents, selections []SpaceDefinitionRef, renames []SpaceTemplateImportRename) (projectTemplateContents, []SpaceTemplateImportItem, error) {
	targetComponents := projectTemplateImportComponents(target)
	added, _, items, err := planTemplateImportComponents(projectTemplateImportComponents(source), targetComponents, selections, renames)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	return projectTemplateContentsFromComponents(target, append(targetComponents, added...)), items, nil
}

// projectTemplateImportSubset isolates the imported graph, including dependencies reused by ID.
// Publication checks can validate the import while the rest of the target remains a work in progress.
func projectTemplateImportSubset(merged projectTemplateContents, items []SpaceTemplateImportItem) projectTemplateContents {
	selected := make(map[SpaceDefinitionRef]bool, len(items))
	for _, item := range items {
		if item.Action == "add" || item.Action == "reuse" {
			selected[SpaceDefinitionRef{Kind: item.Kind, ID: item.TargetID}] = true
		}
	}
	components := projectTemplateImportComponents(merged)
	components = slices.DeleteFunc(components, func(component spaceImportComponent) bool { return !selected[component.Ref] })
	subset := projectTemplateContentsFromComponents(merged, components)
	// Project-wide numbering is validated on the merged draft, outside the selected component graph.
	subset.config.RecordNumberSeries = nil
	return subset
}

func projectTemplateImportComponents(contents projectTemplateContents) []spaceImportComponent {
	components := spaceImportComponents(contents.release.Configuration)
	add := func(kind, id, name string, definition any) {
		component := spaceImportComponent{Ref: SpaceDefinitionRef{Kind: kind, ID: id}, Definition: definition}
		components = append(components, rewriteSpaceImportComponent(component, nil, "", name))
	}
	for _, module := range contents.config.Modules {
		add(projectTemplateComponentModule, module.ID, module.Name, module)
	}
	for _, view := range contents.views {
		add(projectTemplateComponentSharedView, view.SourceID, view.Name, view)
	}
	for _, task := range contents.config.TaskTemplates {
		add(projectTemplateComponentTask, task.ID, task.Name, task)
	}
	for _, rule := range contents.config.AutomationTemplates {
		add(projectTemplateComponentAutomation, rule.ID, rule.Name, rule)
	}
	return components
}

func projectTemplateContentsFromComponents(target projectTemplateContents, components []spaceImportComponent) projectTemplateContents {
	release := *target.release
	release.Configuration = SpaceConfiguration{Revision: release.Configuration.Revision}
	release.Configuration.initializeLists()
	result := projectTemplateContents{release: &release, independent: target.independent}
	existingTasks := indexBy(target.config.TaskTemplates, func(template TaskTemplate) string { return template.ID })
	existingResources := taskResourceIndex(&target.release.Configuration)
	for _, component := range components {
		switch value := component.Definition.(type) {
		case Module:
			result.config.Modules = append(result.config.Modules, value)
		case ProjectTemplateSharedView:
			result.views = append(result.views, value)
		case TaskTemplate:
			if existing, ok := existingTasks[value.ID]; ok {
				restoreMissingTaskResourceFallbacks(&value, existing, existingResources)
			}
			result.config.TaskTemplates = append(result.config.TaskTemplates, value)
		case AutomationTemplate:
			result.config.AutomationTemplates = append(result.config.AutomationTemplates, value)
		default:
			appendSpaceImportComponent(&result.release.Configuration, component)
		}
	}
	config := materializeProjectRelease(*result.release)
	if result.config.Modules != nil {
		config.Modules = result.config.Modules
	}
	config.TaskTemplates, config.AutomationTemplates = result.config.TaskTemplates, result.config.AutomationTemplates
	config.RecordNumberSeries = target.config.RecordNumberSeries
	result.config = config
	return result
}

// Linked fields are absent from the import comparison, but a broken link in a
// destination draft must retain its last effective values for detachment.
func restoreMissingTaskResourceFallbacks(pack *TaskTemplate, existing TaskTemplate, resources map[string]SpaceTaskResource) {
	priorItems := indexBy(existing.Items, func(item TaskTemplateItem) string { return item.ID })
	for i := range pack.Items {
		item := &pack.Items[i]
		prior := priorItems[item.ID]
		if item.ResourceID == "" || resources[item.ResourceID].ID != "" || prior.ResourceID != item.ResourceID {
			continue
		}
		item.TypeID, item.WorkflowID = prior.TypeID, prior.WorkflowID
		item.InputFieldIDs = slices.Clone(prior.InputFieldIDs)
		item.Values = rewriteImportedTemplateFieldValues(prior.Values, func(_, id string) string { return id })
		if prior.EstimateMinutes != nil {
			minutes := *prior.EstimateMinutes
			item.EstimateMinutes = &minutes
		}
	}
}

func rewriteImportedTemplateView(view ProjectTemplateSharedView, id, name string, rewrite func(kind, id string) string) ProjectTemplateSharedView {
	view.SourceID, view.Name = id, name
	view.TypeID = rewrite(spaceDefinitionType, view.TypeID)
	view.GroupFieldID = rewrite(spaceDefinitionField, view.GroupFieldID)
	if view.Columns != nil {
		columns := slices.Clone(*view.Columns)
		for i, column := range columns {
			switch column {
			case "__status", "__assignees", "__schedule", "__type":
			default:
				columns[i] = rewrite(spaceDefinitionField, column)
			}
		}
		view.Columns = &columns
	}
	if view.Filter != nil {
		filter := rewriteImportedTemplateViewFilter(*view.Filter, rewrite)
		view.Filter = &filter
	}
	if view.FormulaSort != nil {
		sort := *view.FormulaSort
		sort.FieldID = rewrite(spaceDefinitionField, sort.FieldID)
		view.FormulaSort = &sort
	}
	return view
}

func rewriteImportedTemplateViewFilter(filter RecordQueryFilter, rewrite func(kind, id string) string) RecordQueryFilter {
	filter.FieldID = rewrite(spaceDefinitionField, filter.FieldID)
	// Select option IDs remain scoped to the imported field definition.
	filter.Value = slices.Clone(filter.Value)
	filter.All = slices.Clone(filter.All)
	for i := range filter.All {
		filter.All[i] = rewriteImportedTemplateViewFilter(filter.All[i], rewrite)
	}
	filter.Any = slices.Clone(filter.Any)
	for i := range filter.Any {
		filter.Any[i] = rewriteImportedTemplateViewFilter(filter.Any[i], rewrite)
	}
	return filter
}

func rewriteImportedTemplateTasks(task TaskTemplate, id, name string, rewrite func(kind, id string) string) TaskTemplate {
	task.ID, task.Name = id, name
	task.ParentTypeID = rewrite(spaceDefinitionType, task.ParentTypeID)
	task.ParentWorkflowID = rewrite(spaceDefinitionWorkflow, task.ParentWorkflowID)
	task.NodeDependencies = normalizeTaskTemplateNodeDependencies(task.NodeDependencies)
	// Date rule endpoints are local to the imported task template or its workflow.
	task.ScheduleRules = slices.Clone(task.ScheduleRules)
	if task.CreateCondition != nil {
		condition := *task.CreateCondition
		condition.FieldID = rewrite(spaceDefinitionField, condition.FieldID)
		task.CreateCondition = &condition
	}
	task.Items = slices.Clone(task.Items)
	for i := range task.Items {
		item := &task.Items[i]
		item.AssigneeRoleID = rewrite(spaceDefinitionRole, item.AssigneeRoleID)
		if item.ResourceID != "" {
			item.ResourceID = rewrite(spaceDefinitionTaskResource, item.ResourceID)
			stripLinkedTaskResourceFields(item)
		} else {
			item.TypeID = rewrite(spaceDefinitionType, item.TypeID)
			item.WorkflowID = rewrite(spaceDefinitionWorkflow, item.WorkflowID)
			item.Values = rewriteImportedTemplateFieldValues(item.Values, rewrite)
			item.InputFieldIDs = rewriteSpaceImportReferences(item.InputFieldIDs, spaceDefinitionField, rewrite)
		}
		item.DependsOn = slices.Clone(item.DependsOn)
		item.ScheduleExcludedPredecessorIDs = slices.Clone(item.ScheduleExcludedPredecessorIDs)
		if item.EstimateMinutes != nil {
			minutes := *item.EstimateMinutes
			item.EstimateMinutes = &minutes
		}
		item.InitialLinks = slices.Clone(item.InitialLinks)
		for j := range item.InitialLinks {
			link := &item.InitialLinks[j]
			link.RelationID = rewrite(spaceDefinitionRelation, link.RelationID)
		}
	}
	return task
}

func rewriteImportedTemplateAutomation(rule AutomationTemplate, id, name string, rewrite func(kind, id string) string) AutomationTemplate {
	rule.ID, rule.Name = id, name
	rule.Trigger.TypeID = rewrite(spaceDefinitionType, rule.Trigger.TypeID)
	rule.Trigger.FieldID = rewrite(spaceDefinitionField, rule.Trigger.FieldID)
	rule.Trigger.WorkflowID = rewrite(spaceDefinitionWorkflow, rule.Trigger.WorkflowID)
	rule.Trigger.NodeIDs = slices.Clone(rule.Trigger.NodeIDs)
	if rule.Trigger.Deadline != nil {
		deadline := *rule.Trigger.Deadline
		if deadline.Recurrence != nil {
			recurrence := *deadline.Recurrence
			recurrence.StopWhen = rewriteImportedAutomationConditions(recurrence.StopWhen, rewrite)
			deadline.Recurrence = &recurrence
		}
		rule.Trigger.Deadline = &deadline
	}
	if rule.Trigger.Dwell != nil {
		dwell := *rule.Trigger.Dwell
		rule.Trigger.Dwell = &dwell
	}
	if rule.Trigger.Collection != nil {
		collection := *rule.Trigger.Collection
		collection.Filters = cloneAutomationCollectionFilters(collection.Filters)
		for i := range collection.Filters {
			filter := &collection.Filters[i]
			if filter.WorkflowID != "" {
				filter.WorkflowID = rewrite(spaceDefinitionWorkflow, filter.WorkflowID)
			}
			if filter.FieldID != "" {
				filter.FieldID = rewrite(spaceDefinitionField, filter.FieldID)
			}
		}
		rule.Trigger.Collection = &collection
	}
	rule.Conditions = rewriteImportedAutomationConditions(rule.Conditions, rewrite)
	rule.Action.TypeID = rewrite(spaceDefinitionType, rule.Action.TypeID)
	rule.Action.WorkflowID = rewrite(spaceDefinitionWorkflow, rule.Action.WorkflowID)
	rule.Action.Values = rewriteImportedTemplateFieldValues(rule.Action.Values, rewrite)
	return rule
}

func rewriteImportedAutomationConditions(conditions []AutomationCondition, rewrite func(kind, id string) string) []AutomationCondition {
	result := slices.Clone(conditions)
	for i := range result {
		condition := &result[i]
		condition.FieldID = rewrite(spaceDefinitionField, condition.FieldID)
		condition.Equals = slices.Clone(condition.Equals)
	}
	return result
}

func rewriteImportedTemplateFieldValues(values map[string]json.RawMessage, rewrite func(kind, id string) string) map[string]json.RawMessage {
	if values == nil {
		return nil
	}
	result := make(map[string]json.RawMessage, len(values))
	// Dependency ordering contributes to the preview digest and must be reproducible.
	for _, id := range slices.Sorted(maps.Keys(values)) {
		result[rewrite(spaceDefinitionField, id)] = slices.Clone(values[id])
	}
	return result
}
