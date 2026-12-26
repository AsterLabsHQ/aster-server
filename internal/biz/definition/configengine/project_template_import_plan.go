package configengine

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

func planProjectTemplateImport(source, target projectTemplateContents, selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename) (projectTemplateContents, []ProjectTemplateImportItem, error) {
	targetComponents := projectTemplateImportComponents(target)
	added, _, items, err := planTemplateImportComponents(projectTemplateImportComponents(source), targetComponents, selections, renames)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	return projectTemplateContentsFromComponents(target, append(targetComponents, added...)), items, nil
}

// projectTemplateImportSubset isolates the imported graph, including dependencies reused by ID.
// Publication checks can validate the import while the rest of the target remains a work in progress.
func projectTemplateImportSubset(merged projectTemplateContents, items []ProjectTemplateImportItem) projectTemplateContents {
	selected := make(map[ProjectTemplateImportReference]bool, len(items))
	for _, item := range items {
		if item.Action == "add" || item.Action == "reuse" {
			selected[ProjectTemplateImportReference{Kind: item.Kind, ID: item.TargetID}] = true
		}
	}
	components := projectTemplateImportComponents(merged)
	components = slices.DeleteFunc(components, func(component projectImportComponent) bool { return !selected[component.Ref] })
	subset := projectTemplateContentsFromComponents(merged, components)
	// Project-wide numbering is validated on the merged draft, outside the selected component graph.
	subset.config.RecordNumberSeries = nil
	return subset
}

func projectTemplateImportComponents(contents projectTemplateContents) []projectImportComponent {
	components := projectImportComponents(contents.definition)
	add := func(kind, id, name string, definition any) {
		component := projectImportComponent{Ref: ProjectTemplateImportReference{Kind: kind, ID: id}, Definition: definition}
		components = append(components, rewriteProjectImportComponent(component, nil, "", name))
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

func projectTemplateContentsFromComponents(target projectTemplateContents, components []projectImportComponent) projectTemplateContents {
	result := projectTemplateContents{definition: ProjectDefinition{Revision: target.definition.Revision}}
	result.definition.InitializeLists()
	existingTasks := indexBy(target.config.TaskTemplates, func(template TaskTemplate) string { return template.ID })
	existingResources := TaskResourceIndex(&target.definition)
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
			appendProjectImportComponent(&result.definition, component)
		}
	}
	config := materializeProjectDefinition(result.definition)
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
func restoreMissingTaskResourceFallbacks(pack *TaskTemplate, existing TaskTemplate, resources map[string]ProjectTaskResource) {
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
	view.TypeID = rewrite(projectDefinitionType, view.TypeID)
	view.Tree = RewriteProjectTreeViewSettings(view.Tree, rewrite)
	view.Schedule = RewriteProjectViewScheduleSettings(view.Schedule, rewrite)
	view.GroupFieldID = rewrite(projectDefinitionField, view.GroupFieldID)
	view.GroupBy = RewriteViewGroupBy(view.GroupBy, rewrite)
	view.Columns = RewriteProjectViewColumns(view.Columns, rewrite)
	view.Filter = CloneRecordFilter(view.Filter, func(id string) string { return rewrite(projectDefinitionField, id) })
	rewriteRecordFilterTypes(view.Filter, func(id string) string { return rewrite(projectDefinitionType, id) })
	if len(view.QuickFilters) != 0 {
		quickFilters := make([]ViewQuickFilter, len(view.QuickFilters))
		for i, quickFilter := range view.QuickFilters {
			quickFilter.Filter = CloneRecordFilter(quickFilter.Filter, func(id string) string { return rewrite(projectDefinitionField, id) })
			rewriteRecordFilterTypes(quickFilter.Filter, func(id string) string { return rewrite(projectDefinitionType, id) })
			quickFilters[i] = quickFilter
		}
		view.QuickFilters = quickFilters
	}
	if view.FormulaSort != nil {
		sort := *view.FormulaSort
		sort.FieldID = rewrite(projectDefinitionField, sort.FieldID)
		view.FormulaSort = &sort
	}
	view.FieldSorts = slices.Clone(view.FieldSorts)
	for i, sort := range view.FieldSorts {
		if sort.FieldID != "" {
			view.FieldSorts[i].FieldID = rewrite(projectDefinitionField, sort.FieldID)
		}
	}
	return view
}

func rewriteImportedTemplateTasks(task TaskTemplate, id, name string, rewrite func(kind, id string) string) TaskTemplate {
	task.ID, task.Name = id, name
	task.ParentTypeID = rewrite(projectDefinitionType, task.ParentTypeID)
	task.ParentWorkflowID = rewrite(projectDefinitionWorkflow, task.ParentWorkflowID)
	task.NodeDependencies = NormalizeTaskTemplateNodeDependencies(task.NodeDependencies)
	// Date rule endpoints are local to the imported task template or its workflow.
	task.ScheduleRules = slices.Clone(task.ScheduleRules)
	if task.CreateCondition != nil {
		condition := *task.CreateCondition
		condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
		task.CreateCondition = &condition
	}
	task.Items = slices.Clone(task.Items)
	for i := range task.Items {
		item := &task.Items[i]
		item.AssigneeRoleID = rewrite(projectDefinitionRole, item.AssigneeRoleID)
		if item.ResourceID != "" {
			item.ResourceID = rewrite(projectDefinitionTaskResource, item.ResourceID)
			StripLinkedTaskResourceFields(item)
		} else {
			item.TypeID = rewrite(projectDefinitionType, item.TypeID)
			item.WorkflowID = rewrite(projectDefinitionWorkflow, item.WorkflowID)
			item.Values = rewriteImportedTemplateFieldValues(item.Values, rewrite)
			item.InputFieldIDs = rewriteProjectImportReferences(item.InputFieldIDs, projectDefinitionField, rewrite)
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
			link.RelationID = rewrite(projectDefinitionRelation, link.RelationID)
		}
	}
	return task
}

func rewriteImportedTemplateAutomation(rule AutomationTemplate, id, name string, rewrite func(kind, id string) string) AutomationTemplate {
	rule.ID, rule.Name = id, name
	rule.Trigger.TypeID = rewrite(projectDefinitionType, rule.Trigger.TypeID)
	rule.Trigger.FieldID = rewrite(projectDefinitionField, rule.Trigger.FieldID)
	rule.Trigger.WorkflowID = rewrite(projectDefinitionWorkflow, rule.Trigger.WorkflowID)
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
				filter.WorkflowID = rewrite(projectDefinitionWorkflow, filter.WorkflowID)
			}
			if filter.FieldID != "" {
				filter.FieldID = rewrite(projectDefinitionField, filter.FieldID)
			}
		}
		rule.Trigger.Collection = &collection
	}
	rule.Conditions = rewriteImportedAutomationConditions(rule.Conditions, rewrite)
	actions := slices.Clone(rule.EffectiveActions())
	for i := range actions {
		actions[i] = rewriteImportedAutomationAction(actions[i], rewrite)
	}
	if len(actions) == 1 {
		rule.Action = actions[0]
		rule.Actions = nil
	} else {
		rule.Action = AutomationAction{}
		rule.Actions = actions
	}
	return rule
}

func rewriteImportedAutomationAction(action AutomationAction, rewrite func(kind, id string) string) AutomationAction {
	action = action.Clone()
	action.TypeID = rewrite(projectDefinitionType, action.TypeID)
	action.WorkflowID = rewrite(projectDefinitionWorkflow, action.WorkflowID)
	action.Values = rewriteImportedTemplateFieldValues(action.Values, rewrite)
	if action.Assignees != nil && action.Assignees.Kind == "role" {
		action.Assignees.RoleID = rewrite(projectDefinitionRole, action.Assignees.RoleID)
	}
	for i := range action.Recipients {
		selector := &action.Recipients[i]
		selector.RoleIDs = rewriteProjectImportReferences(selector.RoleIDs, projectDefinitionRole, rewrite)
	}
	action.NotificationTemplate = action.NotificationTemplate.RewriteFields(func(id string) string {
		return rewrite(projectDefinitionField, id)
	})
	return action
}

func rewriteImportedAutomationConditions(conditions []AutomationCondition, rewrite func(kind, id string) string) []AutomationCondition {
	result := slices.Clone(conditions)
	for i := range result {
		condition := &result[i]
		if condition.FieldID != "" {
			condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
		}
		condition.Equals = slices.Clone(condition.Equals)
		condition.Value = slices.Clone(condition.Value)
		if condition.Property == "type" {
			rewriteConditionTypes(&condition.Equals, rewrite)
			rewriteConditionTypes(&condition.Value, rewrite)
		}
	}
	return result
}

func rewriteConditionTypes(raw *json.RawMessage, rewrite func(kind, id string) string) {
	if len(*raw) == 0 {
		return
	}
	var single string
	if json.Unmarshal(*raw, &single) == nil {
		if encoded, err := json.Marshal(rewrite(projectDefinitionType, single)); err == nil {
			*raw = encoded
		}
		return
	}
	var list []string
	if json.Unmarshal(*raw, &list) == nil {
		rewritten := rewriteProjectImportReferences(list, projectDefinitionType, rewrite)
		if encoded, err := json.Marshal(rewritten); err == nil {
			*raw = encoded
		}
	}
}

func rewriteImportedTemplateFieldValues(values map[string]json.RawMessage, rewrite func(kind, id string) string) map[string]json.RawMessage {
	if values == nil {
		return nil
	}
	result := make(map[string]json.RawMessage, len(values))
	// Dependency ordering contributes to the preview digest and must be reproducible.
	for _, id := range slices.Sorted(maps.Keys(values)) {
		result[rewrite(projectDefinitionField, id)] = slices.Clone(values[id])
	}
	return result
}
