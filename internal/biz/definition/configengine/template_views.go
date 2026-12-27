package configengine

import "slices"

// projectTemplateSnapshot is a stored template version: its own definition plus project content.
type projectTemplateSnapshot struct {
	Modules             []Module               `json:"modules"`
	TaskTemplates       []TaskTemplate         `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate   `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries   `json:"recordNumberSeries,omitzero"`
	SharedViews         []TemplateViewSnapshot `json:"sharedViews,omitempty"`
	Definition          ProjectDefinition      `json:"definition"`
}

// FilterPortableSharedViews filters saved shared project views into portable TemplateViewSnapshots.
func FilterPortableSharedViews(views []SavedView, config ProjectConfig, definition *ProjectDefinition) []TemplateViewSnapshot {
	catalog := viewCatalog{
		Definition:       definition,
		Types:            indexBy(config.Types, func(kind Type) string { return kind.ID }),
		WorkflowStatuses: ViewWorkflowStatuses(definition),
	}
	inputs := make([]TemplateViewSnapshot, 0, len(views))
	for _, view := range views {
		// Workflow limits and lanes stay with the source project.
		view.Board = nil
		input := view.ViewInput
		input.Revision = 0
		if normalizeTemplateViewScope(&input) == nil && validateTemplateViewPortability(input, catalog) == nil && catalog.ValidateSaved(view) == nil {
			inputs = append(inputs, TemplateViewSnapshot{ViewInput: input, SourceID: view.ID})
		}
	}
	return inputs
}

func normalizeTemplateViewScope(input *ViewInput) error {
	if input.Board != nil {
		return invalid("invalid_template_shared_view", "可复用模板视图不能携带看板泳道和在制品上限")
	}
	if input.Visibility == "shared" {
		if err := NormalizeProjectViewCriteriaAudience(input); err != nil {
			return err
		}
	}
	if input.Access != nil {
		return invalid("invalid_template_shared_view", "可复用模板视图不能设置来源项目的访问权限")
	}
	switch input.Scope {
	case "", viewScopeCondition:
		if input.RecordIDs == nil {
			input.Scope = viewScopeCondition
			return nil
		}
	}
	return invalid("invalid_template_shared_view", "可复用模板视图须使用条件范围，不能携带固定工作项清单")
}

func validateTemplateViewPortability(input ViewInput, catalog viewCatalog) error {
	if input.AssigneeID != "" {
		return invalid("invalid_template_shared_view", "可复用模板视图不能筛选项目中的具体执行人员")
	}
	if len(input.Schedule.Assignees()) != 0 {
		return invalid("invalid_template_shared_view", "可复用模板视图不能筛选项目中的具体节点负责人")
	}
	if err := templateViewBusinessLineFilter(input.BusinessLineFilter); err != nil {
		return err
	}
	if input.Filter != nil && templateViewFilterUsesMember(*input.Filter, catalog.Types[input.TypeID].Fields) {
		return invalid("invalid_template_shared_view", "可复用模板视图不能以具体成员标识作为字段筛选值")
	}
	for _, quickFilter := range input.QuickFilters {
		if quickFilter.Filter != nil && templateViewFilterUsesMember(*quickFilter.Filter, catalog.Types[input.TypeID].Fields) {
			return invalid("invalid_template_shared_view", "可复用模板视图不能以具体成员标识作为字段筛选值")
		}
	}
	if input.Mode == projectViewModeTree {
		tree, _, err := ProjectTreeViewDefinition(catalog.Definition, input)
		if err != nil {
			return err
		}
		for _, level := range input.Tree.Levels {
			if level.Filter != nil && templateViewFilterUsesMember(*level.Filter, catalog.Types[ProjectTreeLevelType(tree, level.Level)].Fields) {
				return invalid("invalid_template_shared_view", "可复用模板视图不能以具体成员标识作为字段筛选值")
			}
		}
	}
	return nil
}

func templateViewFilterUsesMember(filter RecordQueryFilter, fields []Field) bool {
	if filter.FieldID != "" || filter.Property != "" {
		if filter.Operator == "is_set" || filter.Operator == "is_empty" || (filter.IncludeCurrentMember && filter.Value == nil) {
			return false
		}
		if filter.Property != "" {
			return filter.Property == "assignee"
		}
		for _, field := range fields {
			if field.ID == filter.FieldID {
				return field.Kind == "member" || field.Kind == "multi_member"
			}
		}
		return false
	}
	for _, child := range filter.All {
		if templateViewFilterUsesMember(child, fields) {
			return true
		}
	}
	for _, child := range filter.Any {
		if templateViewFilterUsesMember(child, fields) {
			return true
		}
	}
	return false
}

func templateViewBusinessLineFilter(filter *BusinessLineFilter) error {
	if filter != nil && len(filter.LineIDs) != 0 {
		return invalid("invalid_template_shared_view", "可复用模板视图须用路由键筛选业务线")
	}
	return nil
}

// Fixed membership and view access belong to their source project. Reject
// stored template settings that could widen a view when built or imported.
func normalizeTemplateViewSnapshots(views []templateViewSnapshot) error {
	for i := range views {
		if err := normalizeTemplateViewScope(&views[i].ViewInput); err != nil {
			return err
		}
		if tree, err := NormalizeProjectTreeViewSettings(views[i].Tree, views[i].FormulaSort); err == nil {
			views[i].Tree = tree
		}
		if schedule, err := NormalizeProjectViewScheduleSettings(views[i].Schedule, views[i].Mode); err == nil {
			views[i].Schedule = schedule
		}
		// PostgreSQL JSONB expands numeric notation. Normalize valid filters
		// on read so live views compare consistently during an upgrade.
		if views[i].Filter != nil {
			if filter, err := NormalizeRecordQueryFilter(views[i].Filter); err == nil {
				views[i].Filter = filter
			}
		}
		if len(views[i].QuickFilters) == 0 {
			views[i].QuickFilters = nil
		} else {
			quickFilters := slices.Clone(views[i].QuickFilters)
			for j := range quickFilters {
				if filter, err := NormalizeRecordQueryFilter(quickFilters[j].Filter); err == nil {
					quickFilters[j].Filter = filter
				}
			}
			views[i].QuickFilters = quickFilters
		}
	}
	return nil
}

// Like restricted draft defaults and formula bodies, criteria on protected
// fields belong to the template management projection. Hide the whole view so
// its preview cannot be mistaken for a wider, unfiltered view.
func redactRestrictedTemplateViews(views []templateViewSnapshot, config *ProjectConfig, definition *ProjectDefinition) []templateViewSnapshot {
	if !slices.ContainsFunc(views, func(view templateViewSnapshot) bool {
		return view.CriteriaAudience == projectViewCriteriaAdmins || view.Filter != nil || len(view.QuickFilters) != 0 ||
			view.FormulaSort != nil || len(view.FieldSorts) != 0 || view.Mode == projectViewModeTree || view.Schedule != nil
	}) {
		return views
	}
	types := indexBy(config.Types, func(kind Type) string { return kind.ID })
	fields := make(map[string]map[string]Field, len(types))
	for id, kind := range types {
		fields[id] = indexBy(kind.Fields, func(field Field) string { return field.ID })
	}
	readRollup := templateViewRollupReadability(definition, types, fields)
	hidden := make(map[string]bool)
	visible := filterReleaseItems(views, func(view templateViewSnapshot) bool {
		if view.CriteriaAudience == projectViewCriteriaAdmins || !templateViewFieldsReadable(view.ViewInput, definition, fields, readRollup) {
			hidden[view.SourceID] = true
			return false
		}
		return true
	})
	if len(hidden) == 0 {
		return views
	}
	config.Modules = slices.Clone(config.Modules)
	for i := range config.Modules {
		if hidden[config.Modules[i].DefaultViewID] {
			config.Modules[i].DefaultViewID = ""
		}
	}
	return visible
}

func templateViewFieldsReadable(input ViewInput, definition *ProjectDefinition, fields map[string]map[string]Field, readRollup func(formulaRollupRef) bool) bool {
	visible := func(typeID string, criteria ViewInput, columns *[]string) bool {
		bound := fields[typeID]
		canRead := formulaReadabilityWithRollups(bound, func(id string) bool { return !bound[id].HasReadRestrictions() }, readRollup)
		if slices.ContainsFunc(ProjectViewExplicitCriteria(criteria), func(id string) bool { return !canRead(id) }) {
			return false
		}
		return columns == nil || !slices.ContainsFunc(*columns, func(id string) bool { return !ProjectViewSystemColumn(id) && !canRead(id) })
	}
	if input.Schedule != nil {
		calendar := input.Schedule.Calendar.FieldIDs()
		if !visible(input.TypeID, ViewInput{GroupBy: input.Schedule.ColorBy}, input.Schedule.Columns) || !visible(input.TypeID, ViewInput{}, &calendar) {
			return false
		}
	}
	if input.Mode != projectViewModeTree {
		return visible(input.TypeID, ViewInput{Filter: input.Filter, QuickFilters: input.QuickFilters, FormulaSort: input.FormulaSort, FieldSorts: input.FieldSorts, GroupBy: input.GroupBy}, nil)
	}
	tree, _, err := ProjectTreeViewDefinition(definition, input)
	if err != nil || !visible(input.TypeID, input, input.Columns) {
		return false
	}
	if input.Schedule != nil && slices.ContainsFunc(input.Schedule.Levels, func(level ProjectViewScheduleLevel) bool {
		return !visible(ProjectTreeLevelType(tree, level.Level), ViewInput{}, level.Columns)
	}) {
		return false
	}
	return !slices.ContainsFunc(input.Tree.Levels, func(level ProjectTreeViewLevel) bool {
		return !visible(ProjectTreeLevelType(tree, level.Level), ViewInput{Filter: level.Filter, FormulaSort: level.FormulaSort}, level.Columns)
	})
}

func templateViewRollupReadability(definition *ProjectDefinition, types map[string]Type, fields map[string]map[string]Field) func(formulaRollupRef) bool {
	readable := make(map[string]bool)
	if definition != nil {
		definition := definition
		readableTypes := make(map[string]ProjectWorkItemType)
		for _, kind := range definition.Types {
			if projectType, exists := types[kind.ID]; exists && len(projectType.ReadGroupIDs) == 0 {
				readableTypes[kind.ID] = kind
			}
		}
		relations := indexBy(definition.Relations, func(relation Relation) string { return relation.ID })
		for _, rollup := range definition.Rollups {
			terminals, err := RollupTerminalTypes(rollup, readableTypes, relations)
			if err != nil {
				continue
			}
			readable[rollup.ID] = true
			if rollup.FieldID == "" {
				continue
			}
			for terminal := range terminals {
				field, exists := fields[terminal][rollup.FieldID]
				if !exists || field.HasReadRestrictions() {
					readable[rollup.ID] = false
					break
				}
			}
		}
	}
	return func(ref formulaRollupRef) bool { return readable[ref.ID] }
}
