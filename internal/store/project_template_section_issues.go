package store

import (
	"context"
	"database/sql"
	"slices"
)

func collectProjectTemplateSectionIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, contents projectTemplateContents, add func(error, TemplatePublicationLocation)) error {
	config := contents.config
	types := indexBy(config.Types, func(kind Type) string { return kind.ID })
	for id, kind := range types {
		if kind.Workflow == nil {
			kind.Workflow = defaultWorkflow()
			types[id] = kind
		}
	}

	catalog := viewCatalog{types: types, workflowStatuses: viewWorkflowStatuses(contents.release)}
	views := make(map[string]ViewInput, len(contents.views))
	viewIDs := make(map[string]bool, len(contents.views))
	for _, view := range contents.views {
		viewIDs[view.SourceID] = true
		if err := validateProjectTemplateView(&view, catalog, views); err != nil {
			add(err, TemplatePublicationLocation{Section: "sharedViews", ID: view.SourceID, Name: view.Name})
		}
	}
	if err := collectTemplateModuleIssues(ctx, tx, tenantID, spaceID, config.Modules, types, views, viewIDs, add); err != nil {
		return err
	}

	var definition *SpaceConfiguration
	if contents.release != nil {
		definition = &contents.release.Configuration
	}
	relations := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
	collectTemplateTaskIssues(config.TaskTemplates, types, relations, definition, !contents.independent && !config.managedDefinitions(), add)
	if len(config.AutomationTemplates) > maxAutomationTemplates {
		add(normalizeAutomationTemplates(config.AutomationTemplates), TemplatePublicationLocation{Section: "automationTemplates"})
		return nil
	}
	seenAutomations := make(map[string]bool, len(config.AutomationTemplates))
	for _, preset := range config.AutomationTemplates {
		location := TemplatePublicationLocation{Section: "automationTemplates", ID: preset.ID, Name: preset.Name}
		if err := normalizeAutomationTemplate(&preset, seenAutomations); err != nil {
			add(err, location)
			continue
		}
		if err := validateAutomationReferences(types, definition, preset.Trigger, preset.Conditions, preset.Action); err != nil {
			add(automationTemplateError(preset.ID, err), location)
		}
	}
	return nil
}

func collectTemplateModuleIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, modules []Module, types map[string]Type, views map[string]ViewInput, viewIDs map[string]bool, add func(error, TemplatePublicationLocation)) error {
	if len(modules) > maxProjectModules {
		add(normalizeModules(modules, types), TemplatePublicationLocation{Section: "modules"})
		return nil
	}
	seen := make(map[string]bool, len(modules))
	var withGroups []Module
	for _, module := range modules {
		location := TemplatePublicationLocation{Section: "modules", ID: module.ID, Name: module.Name}
		if err := normalizeModule(&module, types, seen); err != nil {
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
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM tenant_permission_groups WHERE tenant_id = $1 AND id = ANY($2::text[])
		AND (space_id IS NULL OR space_id = $3)`, tenantID, moduleVisibilityGroupIDs(withGroups), spaceID)
	if err != nil {
		return err
	}
	owned := make(map[string]bool, len(ids))
	for _, id := range ids {
		owned[id] = true
	}
	for _, module := range withGroups {
		if slices.ContainsFunc(module.VisibleGroupIDs, func(id string) bool { return !owned[id] }) {
			add(moduleVisibilityGroupOwnershipError(), TemplatePublicationLocation{Section: "modules", ID: module.ID, Name: module.Name})
		}
	}
	return nil
}

func collectTemplateTaskIssues(templates []TaskTemplate, types map[string]Type, relations map[string]Relation, definition *SpaceConfiguration, requireExplicitFields bool, add func(error, TemplatePublicationLocation)) {
	if len(templates) > maxTaskTemplates {
		add(normalizeTaskTemplates(templates, types, relations, requireExplicitFields), TemplatePublicationLocation{Section: "taskTemplates"})
		return
	}
	var spaceTypes map[string]SpaceType
	var workflows map[string]SpaceWorkflow
	if definition != nil {
		spaceTypes = indexBy(definition.Types, func(kind SpaceType) string { return kind.ID })
		workflows = indexBy(definition.Workflows, func(flow SpaceWorkflow) string { return flow.ID })
	}
	ids := make(map[string]bool, len(templates))
	createRules := make(map[taskTemplateCreateRuleKey]bool)
	resources := taskResourceIndex(definition)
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
			if err := applyTaskResource(item, resources); err != nil {
				add(err, itemLocation(*item))
				continue
			}
			if err := normalizeTaskTemplateItem(item, types, items, requireExplicitFields); err != nil {
				add(err, itemLocation(*item))
				continue
			}
			if definition != nil {
				if err := validateTaskTemplateItemCreateForm(*definition, workflows, spaceTypes[template.ParentTypeID], template.ID, *item); err != nil {
					add(err, itemLocation(*item))
				}
			}
		}
		if len(items) != len(template.Items) {
			// An invalid item can invalidate its neighbors' graph references.
			continue
		}
		if err := validateTaskTemplateDependencies(items); err != nil {
			add(err, location)
			continue
		}
		if item, err := firstInvalidTaskTemplateInitialLink(template, items, relations); err != nil {
			add(err, itemLocation(item))
		}
		if item, err := validateTaskTemplateOwnerNodes(template, spaceTypes[template.ParentTypeID], workflows); err != nil {
			add(err, itemLocation(item))
		}
		if item, err := validateTaskTemplateNodeDependencies(template, spaceTypes[template.ParentTypeID], workflows); err != nil {
			if item.ID != "" {
				add(err, itemLocation(item))
			} else {
				add(err, location)
			}
		}
	}
}
