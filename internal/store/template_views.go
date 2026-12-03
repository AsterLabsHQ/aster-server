package store

import (
	"context"
	"database/sql"
	"slices"

	"github.com/google/uuid"
)

// projectTemplateSnapshot is a stored template version: its own definition plus project content.
type projectTemplateSnapshot struct {
	Modules             []Module               `json:"modules"`
	TaskTemplates       []TaskTemplate         `json:"taskTemplates,omitempty"`
	AutomationTemplates []AutomationTemplate   `json:"automationTemplates,omitempty"`
	RecordNumberSeries  []RecordNumberSeries   `json:"recordNumberSeries,omitzero"`
	SharedViews         []templateViewSnapshot `json:"sharedViews,omitempty"`
	Definition          ProjectDefinition      `json:"definition"`
}

type templateViewSnapshot struct {
	ViewInput
	SourceID string `json:"sourceId,omitempty"`
}

func snapshotSharedViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]templateViewSnapshot, error) {
	views, err := queryRows(ctx, tx, scanView, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND access_mode = 'project' AND deleted_at IS NULL
		ORDER BY settings->>'name', id`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	catalog := viewCatalog{
		definition:       definition,
		types:            indexBy(config.Types, func(kind Type) string { return kind.ID }),
		workflowStatuses: viewWorkflowStatuses(definition),
	}
	inputs := make([]templateViewSnapshot, 0, len(views))
	for _, view := range views {
		input := view.ViewInput
		input.Revision = 0
		if normalizeTemplateViewScope(&input) == nil && validateTemplateViewPortability(input, catalog) == nil && catalog.validateSaved(view) == nil {
			inputs = append(inputs, templateViewSnapshot{ViewInput: input, SourceID: view.ID})
		}
	}
	return inputs, nil
}

func normalizeTemplateViewScope(input *ViewInput) error {
	if input.Visibility == "shared" {
		if err := normalizeProjectViewCriteriaAudience(input); err != nil {
			return err
		}
	}
	if input.Access != nil {
		return invalid("invalid_template_shared_view", "可复用模板视图不能设置来源项目的访问权限")
	}
	switch input.Scope {
	case "", viewScopeCondition:
		if input.RecordIDs == nil {
			input.Scope = ""
			return nil
		}
	}
	return invalid("invalid_template_shared_view", "可复用模板视图须使用条件范围，不能携带固定工作项清单")
}

func validateTemplateViewPortability(input ViewInput, catalog viewCatalog) error {
	if input.AssigneeID != "" {
		return invalid("invalid_template_shared_view", "可复用模板视图不能筛选项目中的具体执行人员")
	}
	if len(input.Schedule.assignees()) != 0 {
		return invalid("invalid_template_shared_view", "可复用模板视图不能筛选项目中的具体节点负责人")
	}
	if err := templateViewBusinessLineFilter(input.BusinessLineFilter); err != nil {
		return err
	}
	if input.Filter != nil && templateViewFilterUsesMember(*input.Filter, catalog.types[input.TypeID].Fields) {
		return invalid("invalid_template_shared_view", "可复用模板视图不能以具体成员标识作为字段筛选值")
	}
	if input.Mode == projectViewModeTree {
		tree, _, err := projectTreeViewDefinition(catalog.definition, input)
		if err != nil {
			return err
		}
		for _, level := range input.Tree.Levels {
			if level.Filter != nil && templateViewFilterUsesMember(*level.Filter, catalog.types[projectTreeLevelType(tree, level.Level)].Fields) {
				return invalid("invalid_template_shared_view", "可复用模板视图不能以具体成员标识作为字段筛选值")
			}
		}
	}
	return nil
}

func templateViewFilterUsesMember(filter RecordQueryFilter, fields []Field) bool {
	if filter.FieldID != "" {
		if filter.Operator == "is_set" || filter.Operator == "is_empty" {
			return false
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
		if tree, err := normalizeProjectTreeViewSettings(views[i].Tree, views[i].FormulaSort); err == nil {
			views[i].Tree = tree
		}
		if schedule, err := normalizeProjectViewScheduleSettings(views[i].Schedule, views[i].Mode); err == nil {
			views[i].Schedule = schedule
		}
		if views[i].Filter == nil {
			continue
		}
		// PostgreSQL JSONB expands numeric notation. Normalize valid filters
		// on read so live views compare consistently during an upgrade.
		if filter, err := normalizeRecordQueryFilter(views[i].Filter); err == nil {
			views[i].Filter = filter
		}
	}
	return nil
}

// Like restricted draft defaults and formula bodies, criteria on protected
// fields belong to the template management projection. Hide the whole view so
// its preview cannot be mistaken for a wider, unfiltered view.
func redactRestrictedTemplateViews(views []templateViewSnapshot, config *ProjectConfig, definition *ProjectDefinition) []templateViewSnapshot {
	if !slices.ContainsFunc(views, func(view templateViewSnapshot) bool {
		return view.CriteriaAudience == projectViewCriteriaAdmins || view.Filter != nil || view.FormulaSort != nil || view.Mode == projectViewModeTree || view.Schedule != nil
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
		canRead := formulaReadabilityWithRollups(bound, func(id string) bool { return !bound[id].hasReadRestrictions() }, readRollup)
		if slices.ContainsFunc(projectViewExplicitCriteria(criteria), func(id string) bool { return !canRead(id) }) {
			return false
		}
		return columns == nil || !slices.ContainsFunc(*columns, func(id string) bool { return !projectViewSystemColumn(id) && !canRead(id) })
	}
	if input.Schedule != nil && !visible(input.TypeID, ViewInput{}, input.Schedule.Columns) {
		return false
	}
	if input.Mode != projectViewModeTree {
		return visible(input.TypeID, ViewInput{Filter: input.Filter, FormulaSort: input.FormulaSort}, nil)
	}
	tree, _, err := projectTreeViewDefinition(definition, input)
	if err != nil || !visible(input.TypeID, input, input.Columns) {
		return false
	}
	if input.Schedule != nil && slices.ContainsFunc(input.Schedule.Levels, func(level ProjectViewScheduleLevel) bool {
		return !visible(projectTreeLevelType(tree, level.Level), ViewInput{}, level.Columns)
	}) {
		return false
	}
	return !slices.ContainsFunc(input.Tree.Levels, func(level ProjectTreeViewLevel) bool {
		return !visible(projectTreeLevelType(tree, level.Level), ViewInput{Filter: level.Filter, FormulaSort: level.FormulaSort}, level.Columns)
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
			terminals, err := rollupTerminalTypes(rollup, readableTypes, relations)
			if err != nil {
				continue
			}
			readable[rollup.ID] = true
			if rollup.FieldID == "" {
				continue
			}
			for terminal := range terminals {
				field, exists := fields[terminal][rollup.FieldID]
				if !exists || field.hasReadRestrictions() {
					readable[rollup.ID] = false
					break
				}
			}
		}
	}
	return func(ref formulaRollupRef) bool { return readable[ref.ID] }
}

func restoreSharedViews(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, views []templateViewSnapshot, definition *ProjectDefinition) (map[string]string, error) {
	ids := make(map[string]string, len(views))
	for _, view := range views {
		input := view.ViewInput
		if input.Visibility != "shared" {
			continue
		}
		if err := normalizeTemplateViewScope(&input); err != nil {
			return nil, err
		}
		binding, err := bindProjectTreeView(definition, input)
		if err != nil {
			return nil, err
		}
		body, err := marshalProjectViewSettings(input, binding)
		if err != nil {
			return nil, err
		}
		id := uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_views
			(tenant_id, project_id, id, created_by_member_id, visibility, revision, settings)
			VALUES ($1, $2, $3, $4, 'shared', 1, $5)`,
			actor.TenantID, projectID, id, actor.MemberID, string(body)); err != nil {
			return nil, err
		}
		if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, projectID, "view", id, input.Name); err != nil {
			return nil, err
		}
		if view.SourceID != "" {
			ids[view.SourceID] = id
		}
	}
	return ids, nil
}
