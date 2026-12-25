package configengine

import "slices"

// CollectProjectTemplateSectionIssues validates template views, modules, task templates, and automation templates.
func CollectProjectTemplateSectionIssues(bundle TemplateBundle, lookup SpaceGroupLookup, add func(error, TemplatePublicationLocation)) error {
	contents := projectTemplateContents{config: bundle.Config, definition: bundle.Definition, views: bundle.Views}
	config := contents.config
	types := indexBy(config.Types, func(kind Type) string { return kind.ID })
	for id, kind := range types {
		if kind.Workflow == nil {
			kind.Workflow = DefaultWorkflow()
			types[id] = kind
		}
	}

	catalog := viewCatalog{Definition: &contents.definition, Types: types, WorkflowStatuses: ViewWorkflowStatuses(&contents.definition)}
	views := make(map[string]ViewInput, len(contents.views))
	viewIDs := make(map[string]bool, len(contents.views))
	for _, view := range contents.views {
		viewIDs[view.SourceID] = true
		if err := validateProjectTemplateView(&view, catalog, views); err != nil {
			add(err, TemplatePublicationLocation{Section: "sharedViews", ID: view.SourceID, Name: view.Name})
		}
	}
	if err := collectTemplateModuleIssues(lookup, config.Modules, types, views, viewIDs, add); err != nil {
		return err
	}

	relations := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
	collectTemplateTaskIssues(config.TaskTemplates, types, relations, &contents.definition, add)
	if len(config.AutomationTemplates) > maxAutomationTemplates {
		add(NormalizeAutomationTemplates(config.AutomationTemplates), TemplatePublicationLocation{Section: "automationTemplates"})
		return nil
	}
	seenAutomations := make(map[string]bool, len(config.AutomationTemplates))
	for _, preset := range config.AutomationTemplates {
		location := TemplatePublicationLocation{Section: "automationTemplates", ID: preset.ID, Name: preset.Name}
		if err := NormalizeAutomationTemplate(&preset, seenAutomations); err != nil {
			add(err, location)
			continue
		}
		if err := ValidateAutomationRuleReferences(types, &contents.definition, preset.Trigger, preset.EffectiveConditionMatch(), preset.Conditions, preset.EffectiveActions()); err != nil {
			add(AutomationTemplateError(preset.ID, err), location)
		}
	}
	return nil
}

func collectTemplateModuleIssues(lookup SpaceGroupLookup, modules []Module, types map[string]Type, views map[string]ViewInput, viewIDs map[string]bool, add func(error, TemplatePublicationLocation)) error {
	if len(modules) > maxProjectModules {
		add(NormalizeModules(modules, types), TemplatePublicationLocation{Section: "modules"})
		return nil
	}
	seen := make(map[string]bool, len(modules))
	var withGroups []Module
	for _, module := range modules {
		location := TemplatePublicationLocation{Section: "modules", ID: module.ID, Name: module.Name}
		if err := NormalizeModule(&module, types, seen); err != nil {
			add(err, location)
			continue
		}
		// If a referenced view exists but failed its own validation, report its issue once.
		if _, valid := views[module.DefaultViewID]; valid || !viewIDs[module.DefaultViewID] {
			if err := validateProjectTemplateDefaultView(module, views); err != nil {
				add(err, location)
				continue
			}
		}
		if len(module.VisibleGroupIDs) != 0 {
			withGroups = append(withGroups, module)
		}
	}
	if len(withGroups) == 0 {
		return nil
	}
	owned, err := lookup(ModuleVisibilityGroupIDs(withGroups))
	if err != nil {
		return err
	}
	for _, module := range withGroups {
		if slices.ContainsFunc(module.VisibleGroupIDs, func(id string) bool { return !owned[id] }) {
			add(ModuleVisibilityGroupOwnershipError(), TemplatePublicationLocation{Section: "modules", ID: module.ID, Name: module.Name})
		}
	}
	return nil
}

// CollectProjectTaskTemplateIssues reports task template issues with their exact locations.
func CollectProjectTaskTemplateIssues(templates []TaskTemplate, types []Type, relations []Relation, definition *ProjectDefinition, add func(error, TemplatePublicationLocation)) {
	typeMap := indexBy(types, func(kind Type) string { return kind.ID })
	for id, kind := range typeMap {
		if kind.Workflow == nil {
			kind.Workflow = DefaultWorkflow()
			typeMap[id] = kind
		}
	}
	collectTemplateTaskIssues(templates, typeMap, indexBy(relations, func(relation Relation) string { return relation.ID }), definition, add)
}

func collectTemplateTaskIssues(templates []TaskTemplate, types map[string]Type, relations map[string]Relation, definition *ProjectDefinition, add func(error, TemplatePublicationLocation)) {
	if len(templates) > maxTaskTemplates {
		add(NormalizeTaskTemplates(templates, types, relations), TemplatePublicationLocation{Section: "taskTemplates"})
		return
	}
	var projectTypes map[string]ProjectWorkItemType
	var workflows map[string]ProjectWorkflow
	if definition != nil {
		projectTypes = indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
		workflows = indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })
	}
	ids := make(map[string]bool, len(templates))
	createRules := make(map[taskTemplateCreateRuleKey]bool)
	resources := TaskResourceIndex(definition)
	for _, template := range templates {
		location := TemplatePublicationLocation{Section: "taskTemplates", ID: template.ID, Name: template.Name}
		if err := normalizeTaskTemplateHeader(&template, types, ids, createRules); err != nil {
			add(err, location)
			continue
		}
		itemLocation := func(item TaskTemplateItem) TemplatePublicationLocation {
			return TemplatePublicationLocation{Section: location.Section, ID: location.ID, Name: location.Name, ItemID: item.ID, ItemName: item.Title}
		}
		template.Items = slices.Clone(template.Items)
		items := make(map[string]TaskTemplateItem, len(template.Items))
		for i := range template.Items {
			item := &template.Items[i]
			if err := ApplyTaskResource(item, resources); err != nil {
				add(err, itemLocation(*item))
				continue
			}
			if err := NormalizeTaskTemplateItem(item, types, items); err != nil {
				add(err, itemLocation(*item))
				continue
			}
			if definition != nil {
				if err := ValidateTaskTemplateItemCreateForm(*definition, workflows, projectTypes[template.ParentTypeID], template.ID, *item); err != nil {
					add(err, itemLocation(*item))
				}
			}
		}
		if len(items) != len(template.Items) {
			// An invalid item can invalidate its neighbors' graph references.
			continue
		}
		if err := ValidateTaskTemplateDependencies(items); err != nil {
			add(err, location)
			continue
		}
		if item, err := firstInvalidTaskTemplateInitialLink(template, items, relations); err != nil {
			add(err, itemLocation(item))
		}
		if item, err := validateTaskTemplateOwnerNodes(template, projectTypes[template.ParentTypeID], workflows); err != nil {
			add(err, itemLocation(item))
		}
		if item, err := validateTaskTemplateNodeDependencies(template, projectTypes[template.ParentTypeID], workflows); err != nil {
			if item.ID != "" {
				add(err, itemLocation(item))
			} else {
				add(err, location)
			}
		}
	}
}
