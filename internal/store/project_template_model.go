package store

import (
	"encoding/json"
	"maps"
	"slices"
)

// SourceID identifies a portable view within the template. Instantiation assigns a new ID.
type ProjectTemplateSharedView = templateViewSnapshot

// projectTemplateContents is a template version in memory. config is materialized from the
// template's own definition and carries its project content.
type projectTemplateContents struct {
	config                      ProjectConfig
	definition                  ProjectDefinition
	views                       []ProjectTemplateSharedView
	sourceProjectConfigRevision int64
}

func (contents projectTemplateContents) snapshot() ([]byte, error) {
	definition := contents.definition
	definition.Revision = 0
	return json.Marshal(projectTemplateSnapshot{
		Modules: contents.config.Modules, TaskTemplates: contents.config.TaskTemplates, SharedViews: contents.views,
		AutomationTemplates: contents.config.AutomationTemplates, RecordNumberSeries: contents.config.RecordNumberSeries,
		Definition: definition,
	})
}

func decodeProjectTemplateSnapshot(raw []byte) (projectTemplateContents, error) {
	var snapshot projectTemplateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return projectTemplateContents{}, err
	}
	if err := normalizeTemplateViewSnapshots(snapshot.SharedViews); err != nil {
		return projectTemplateContents{}, err
	}
	return projectTemplateContentsFor(snapshot.Definition, snapshot.Modules, snapshot.TaskTemplates,
		snapshot.AutomationTemplates, snapshot.RecordNumberSeries, snapshot.SharedViews), nil
}

func projectTemplateContentsFor(definition ProjectDefinition, modules []Module, tasks []TaskTemplate,
	automations []AutomationTemplate, series []RecordNumberSeries, views []ProjectTemplateSharedView) projectTemplateContents {
	config := materializeProjectDefinition(definition)
	config.Modules, config.TaskTemplates = modules, tasks
	config.AutomationTemplates, config.RecordNumberSeries = automations, series
	return projectTemplateContents{config: config, definition: definition, views: views}
}

func (contents *projectTemplateContents) applyDraftEdits(input SaveProjectTemplateDraftInput) error {
	if input.Definition != nil {
		// A template's definition has no revision of its own: the draft revision tracks edits.
		definition := *input.Definition
		definition.Revision = 0
		if err := normalizeProjectDefinition(&definition); err != nil {
			return err
		}
		serialized, err := json.Marshal(definition)
		if err != nil {
			return err
		}
		if len(serialized) > maxProjectDefinitionBytes {
			return invalid("project_definition_limit", "模板定义草稿超出 1 MiB 上限")
		}
		*contents = projectTemplateContentsFor(definition, contents.config.Modules, contents.config.TaskTemplates,
			contents.config.AutomationTemplates, contents.config.RecordNumberSeries, contents.views)
	}
	if input.Modules != nil {
		contents.config.Modules = slices.Clone(*input.Modules)
	}
	if input.TaskTemplates != nil {
		contents.config.TaskTemplates = slices.Clone(*input.TaskTemplates)
		for i := range contents.config.TaskTemplates {
			pack := &contents.config.TaskTemplates[i]
			if err := validateTaskTemplateNodeDependencyShape(*pack); err != nil {
				return err
			}
			if err := normalizeTaskTemplateScheduleRules(pack); err != nil {
				return err
			}
			pack.Items = slices.Clone(pack.Items)
			for j := range pack.Items {
				if nodeID := pack.Items[j].OwnerNodeID; nodeID != "" && !configIdentifier.MatchString(nodeID) {
					return invalidTaskTemplateOwnerNode()
				}
				if err := normalizeTaskTemplateScheduleExclusions(&pack.Items[j]); err != nil {
					return err
				}
			}
			pack.NodeDependencies = normalizeTaskTemplateNodeDependencies(pack.NodeDependencies)
		}
	}
	if input.SharedViews != nil {
		if len(*input.SharedViews) > 160 {
			return invalid("invalid_template_shared_views", "模板最多可编辑 160 个共享视图")
		}
		contents.views = slices.Clone(*input.SharedViews)
		for i := range contents.views {
			view := &contents.views[i]
			if err := normalizeTemplateViewScope(&view.ViewInput); err != nil {
				return err
			}
			if err := templateViewBusinessLineFilter(view.BusinessLineFilter); err != nil {
				return err
			}
			var err error
			view.BusinessLineFilter, err = normalizeBusinessLineFilter(view.BusinessLineFilter)
			if err != nil {
				return err
			}
		}
	}
	if input.AutomationTemplates != nil {
		contents.config.AutomationTemplates = slices.Clone(*input.AutomationTemplates)
		if err := normalizeAutomationTemplates(contents.config.AutomationTemplates); err != nil {
			return err
		}
	}
	if input.RecordNumberSeries != nil {
		var err error
		contents.config.RecordNumberSeries, err = normalizeRecordNumberSeries(*input.RecordNumberSeries, nil)
		if err != nil {
			return err
		}
	}
	// Structural editing can temporarily leave references unresolved; publication validates the
	// complete definition graph.
	var err error
	contents.config.TaskTemplates, err = materializeTaskTemplateResources(contents.config.TaskTemplates, &contents.definition, false)
	return err
}

func (contents *projectTemplateContents) validate() error {
	definition := &contents.definition
	templates, err := materializeTaskTemplateResources(contents.config.TaskTemplates, definition, true)
	if err != nil {
		return err
	}
	contents.config.TaskTemplates = templates
	config, err := normalizeConfigWithCatalog(contents.config, definition)
	if err != nil {
		return err
	}
	contents.config = config
	if err := validateTaskTemplateCreateForms(contents.definition, config.TaskTemplates); err != nil {
		return err
	}
	catalog := viewCatalog{definition: definition, types: indexBy(config.Types, func(kind Type) string { return kind.ID }),
		workflowStatuses: viewWorkflowStatuses(definition)}
	views := make(map[string]ViewInput, len(contents.views))
	for i := range contents.views {
		view := &contents.views[i]
		if err := validateProjectTemplateView(view, catalog, views); err != nil {
			return err
		}
	}
	for _, module := range config.Modules {
		if err := validateProjectTemplateDefaultView(module, views); err != nil {
			return err
		}
	}
	return nil
}

func validateProjectTemplateView(view *ProjectTemplateSharedView, catalog viewCatalog, views map[string]ViewInput) error {
	if _, duplicate := views[view.SourceID]; duplicate || !configIdentifier.MatchString(view.SourceID) || view.Visibility != "shared" || view.Revision != 0 {
		return invalid("invalid_template_shared_view", "模板视图须有唯一标识，为共享视图且不绑定来源版本")
	}
	if err := normalizeTemplateViewScope(&view.ViewInput); err != nil {
		return err
	}
	if err := normalizeView(&view.ViewInput); err != nil {
		return err
	}
	if err := validateTemplateViewPortability(view.ViewInput, catalog); err != nil {
		return err
	}
	if err := catalog.validate(view.ViewInput); err != nil {
		return err
	}
	views[view.SourceID] = view.ViewInput
	return nil
}

func validateProjectTemplateDefaultView(module Module, views map[string]ViewInput) error {
	if module.DefaultViewID != "" && views[module.DefaultViewID].TypeID != module.TypeID {
		return invalid("invalid_module_default_view", "模板模块的默认视图须为模板内同类型的共享视图")
	}
	return nil
}

func (contents *projectTemplateContents) validateAutomationPresets() error {
	return validateAutomationTemplates(contents.config.AutomationTemplates, contents.config.Types, &contents.definition)
}

func (contents projectTemplateContents) preview(includeRestricted bool) (ProjectConfig, *ProjectDefinition, []ProjectTemplateSharedView) {
	// A preview shows the configuration a new project would start with.
	contents.config.Revision = 1
	if contents.config.Types == nil {
		contents.config.Types = []Type{}
	}
	if contents.config.Modules == nil {
		contents.config.Modules = []Module{}
	}
	if contents.config.Relations == nil {
		contents.config.Relations = []Relation{}
	}
	if contents.views == nil {
		contents.views = []ProjectTemplateSharedView{}
	}
	if !includeRestricted {
		contents.views = redactRestrictedTemplateViews(contents.views, &contents.config, &contents.definition)
	}
	definition := contents.definition
	if !includeRestricted {
		redactRestrictedDefinitionData(&definition)
	}
	if !includeRestricted {
		contents.config.Types = slices.Clone(contents.config.Types)
		restricted := make(map[string]map[string]bool, len(contents.config.Types))
		for i := range contents.config.Types {
			kind := &contents.config.Types[i]
			kind.VisibilityRules = nil
			kind.Fields = redactUnscopedFieldMetadata(kind.Fields)
			fields := make(map[string]bool)
			for _, field := range kind.Fields {
				fields[field.ID] = len(field.ReadRoleIDs) > 0 || len(field.ReadGroupIDs) > 0
			}
			restricted[kind.ID] = fields
		}
		contents.config.TaskTemplates = slices.Clone(contents.config.TaskTemplates)
		for i := range contents.config.TaskTemplates {
			template := &contents.config.TaskTemplates[i]
			if condition := template.CreateCondition; condition != nil && restricted[template.ParentTypeID][condition.FieldID] {
				template.CreateCondition = nil
			}
			template.Items = slices.Clone(template.Items)
			for j := range template.Items {
				item := &template.Items[j]
				item.ResourceID = ""
				item.Values = maps.Clone(item.Values)
				for id := range item.Values {
					if restricted[item.TypeID][id] {
						delete(item.Values, id)
					}
				}
			}
		}
	}
	return contents.config, &definition, contents.views
}

func filterProjectTemplateReleaseGroupRestrictedTypes(preview *ProjectTemplateRelease, groups []string) {
	config := &preview.Configuration
	visibleTypes := filterReleaseItems(config.Types, func(kind Type) bool {
		return len(kind.ReadGroupIDs) == 0 || matchesGroupIDs(groups, kind.ReadGroupIDs)
	})
	if len(visibleTypes) == len(config.Types) {
		return
	}
	config.Types = visibleTypes
	types := indexBy(visibleTypes, func(kind Type) string { return kind.ID })
	config.Modules = keepModulesForTypes(config.Modules, visibleTypes)
	config.Relations = filterReleaseItems(config.Relations, func(relation Relation) bool {
		return types[relation.SourceTypeID].ID != "" && types[relation.TargetTypeID].ID != ""
	})
	config.TaskTemplates = filterReleaseItems(config.TaskTemplates, func(template TaskTemplate) bool {
		return types[template.ParentTypeID].ID != "" && !slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool {
			return types[item.TypeID].ID == ""
		})
	})
	if len(config.RecordNumberSeries) != 0 {
		visibleSeries := make([]RecordNumberSeries, 0, len(config.RecordNumberSeries))
		for _, series := range config.RecordNumberSeries {
			series.TypeIDs = filterReleaseItems(series.TypeIDs, func(typeID string) bool { return types[typeID].ID != "" })
			if len(series.TypeIDs) != 0 {
				visibleSeries = append(visibleSeries, series)
			}
		}
		config.RecordNumberSeries = visibleSeries
	}
	if preview.Definition != nil {
		preview.Definition = projectRuntimeDefinition(preview.Definition, config.Types)
	}
	hiddenTrees := make(map[string]bool)
	preview.SharedViews = filterReleaseItems(preview.SharedViews, func(view ProjectTemplateSharedView) bool {
		if view.Mode == projectViewModeTree {
			_, _, err := projectTreeViewDefinition(preview.Definition, view.ViewInput)
			if err != nil {
				hiddenTrees[view.SourceID] = true
				return false
			}
		}
		return view.TypeID == "" || types[view.TypeID].ID != ""
	})
	if len(hiddenTrees) != 0 {
		config.Modules = slices.Clone(config.Modules)
		for i := range config.Modules {
			if hiddenTrees[config.Modules[i].DefaultViewID] {
				config.Modules[i].DefaultViewID = ""
			}
		}
	}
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
