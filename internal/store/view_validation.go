package store

import (
	"context"
	"database/sql"
	"slices"
)

type viewCatalog struct {
	definition       *ProjectDefinition
	types            map[string]Type
	members          map[string]bool
	businessLineIDs  map[string]bool
	workflowStatuses map[string]map[string]bool
	historical       map[string]map[string]bool
}

func readViewCatalog(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []SavedView) (viewCatalog, error) {
	for _, view := range views {
		if view.TypeID == "" {
			continue
		}
		types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
		if err != nil {
			return viewCatalog{}, err
		}
		return readViewCatalogForTypes(ctx, tx, tenantID, projectID, views, types)
	}
	return readViewCatalogForTypes(ctx, tx, tenantID, projectID, views, nil)
}

func readViewCatalogForTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []SavedView, types []Type) (viewCatalog, error) {
	byType := indexBy(types, func(kind Type) string { return kind.ID })
	var definition *ProjectDefinition
	for _, view := range views {
		kind, ok := byType[view.TypeID]
		needsStatus := ok && view.StatusID != "" && !workflowHasStatus(kind.Workflow, view.StatusID)
		needsCriteria := view.CriteriaAudience == projectViewCriteriaReaders && len(projectViewExplicitCriteria(view.ViewInput)) != 0
		if !needsStatus && !needsCriteria && view.Mode != projectViewModeTree {
			continue
		}
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects
			WHERE tenant_id = $1 AND id = $2`, tenantID, projectID).Scan(&revision); err != nil {
			return viewCatalog{}, err
		}
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return viewCatalog{}, err
		}
		definition = &loaded
		break
	}
	return readViewCatalogAtRelease(ctx, tx, tenantID, projectID, views, byType, definition)
}

func readViewCatalogAtRelease(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []SavedView, types map[string]Type, definition *ProjectDefinition) (viewCatalog, error) {
	result := viewCatalog{definition: definition, types: types, workflowStatuses: viewWorkflowStatuses(definition)}
	var withAssignee bool
	var lineIDs []string
	var unresolved []string
	for _, view := range views {
		withAssignee = withAssignee || view.AssigneeID != "" || len(view.Schedule.assignees()) != 0
		if view.BusinessLineFilter != nil {
			lineIDs = append(lineIDs, view.BusinessLineFilter.LineIDs...)
		}
		kind, ok := result.types[view.TypeID]
		if ok && view.StatusID != "" && !workflowHasStatus(kind.Workflow, view.StatusID) && !result.workflowStatuses[view.TypeID][view.StatusID] {
			unresolved = append(unresolved, view.TypeID)
		}
	}
	if len(unresolved) > 0 {
		historical, err := historicalViewStatuses(ctx, tx, tenantID, projectID, unresolved)
		if err != nil {
			return viewCatalog{}, err
		}
		result.historical = historical
	}
	if withAssignee {
		members, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT member_id FROM project_members WHERE tenant_id = $1 AND project_id = $2`, tenantID, projectID)
		if err != nil {
			return viewCatalog{}, err
		}
		result.members = make(map[string]bool, len(members))
		for _, id := range members {
			result.members[id] = true
		}
	}
	if len(lineIDs) > 0 {
		lines, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT line.id FROM projects project JOIN space_business_lines line
			ON (line.tenant_id, line.space_id) = (project.tenant_id, project.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) AND line.id = ANY($3::text[])`,
			tenantID, projectID, lineIDs)
		if err != nil {
			return viewCatalog{}, err
		}
		result.businessLineIDs = make(map[string]bool, len(lines))
		for _, id := range lines {
			result.businessLineIDs[id] = true
		}
	}
	return result, nil
}

func viewWorkflowStatuses(definition *ProjectDefinition) map[string]map[string]bool {
	if definition == nil {
		return nil
	}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	result := make(map[string]map[string]bool, len(definition.Types))
	for _, kind := range definition.Types {
		statusIDs := map[string]bool{}
		for _, id := range kind.WorkflowIDs {
			for _, status := range workflows[id].Statuses {
				statusIDs[status.ID] = true
			}
		}
		result[kind.ID] = statusIDs
	}
	return result
}

func historicalViewStatuses(ctx context.Context, tx *sql.Tx, tenantID, projectID string, typeIDs []string) (map[string]map[string]bool, error) {
	type statusRef struct{ typeID, statusID string }
	items, err := queryRows(ctx, tx, func(row scanner) (statusRef, error) {
		var ref statusRef
		err := row.Scan(&ref.typeID, &ref.statusID)
		return ref, err
	}, `SELECT DISTINCT pinned.type_id, status->>'id'
		FROM (
			SELECT DISTINCT type_id, flow_config_revision, flow_key FROM records
			WHERE tenant_id = $1 AND project_id = $2 AND type_id = ANY($3::text[]) AND archived_at IS NULL
		) pinned
		JOIN project_record_flows actual ON (actual.tenant_id, actual.project_id, actual.config_revision, actual.type_id, actual.flow_key)
			= ($1, $2, pinned.flow_config_revision, pinned.type_id, pinned.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(actual.snapshot->'statuses') status`,
		tenantID, projectID, typeIDs)
	if err != nil {
		return nil, err
	}
	result := map[string]map[string]bool{}
	for _, item := range items {
		if result[item.typeID] == nil {
			result[item.typeID] = map[string]bool{}
		}
		result[item.typeID][item.statusID] = true
	}
	return result, nil
}

func workflowHasStatus(workflow *Workflow, id string) bool {
	if workflow == nil {
		return false
	}
	for _, status := range workflow.Statuses {
		if status.ID == id {
			return true
		}
	}
	return false
}

func (catalog viewCatalog) validate(input ViewInput) error {
	return catalog.validateView(input, nil)
}

func (catalog viewCatalog) validateSaved(view SavedView) error {
	return catalog.validateView(view.ViewInput, &view.treeBinding)
}

func (catalog viewCatalog) validateView(input ViewInput, treeBinding *string) error {
	var fields map[string]Field
	if input.TypeID != "" {
		kind, ok := catalog.types[input.TypeID]
		if !ok {
			return invalid("unknown_view_type", "请选择当前项目的工作项类型")
		}
		fields = indexBy(kind.Fields, func(field Field) string { return field.ID })
		if input.StatusID != "" && !workflowHasStatus(kind.Workflow, input.StatusID) &&
			!catalog.workflowStatuses[input.TypeID][input.StatusID] && !catalog.historical[input.TypeID][input.StatusID] {
			return invalid("unknown_view_status", "请选择该工作项类型中的状态")
		}
	} else if input.StatusID != "" && input.StatusID != "todo" && input.StatusID != "in_progress" && input.StatusID != "done" {
		return invalid("unknown_view_status", "全部工作项视图请使用状态分类")
	}
	if input.AssigneeID != "" && !catalog.members[input.AssigneeID] {
		return invalid("unknown_view_assignee", "请选择当前项目的执行人员")
	}
	if input.BusinessLineFilter != nil && slices.ContainsFunc(input.BusinessLineFilter.LineIDs, func(id string) bool {
		return !catalog.businessLineIDs[id]
	}) {
		return invalid("unknown_view_business_line", "请选择项目所在空间中的业务线")
	}
	if input.GroupFieldID != "" && fields[input.GroupFieldID].Kind != "select" {
		return invalid("unknown_view_group", "视图分组须使用根类型的单选字段")
	}
	if err := validateViewColumns(input.Columns, fields); err != nil {
		return err
	}
	if err := validateViewFieldCriteria(input, fields); err != nil {
		return err
	}
	if err := catalog.validateCriteriaAudience(input); err != nil {
		return err
	}
	if input.Mode != projectViewModeTree {
		return catalog.validateSchedule(input.Schedule, ProjectHierarchyTree{}, fields)
	}
	if input.Tree != nil && !validProjectTreeViewSort(input.Tree.RootSort, input.FormulaSort) {
		return invalid("invalid_tree_view_sort", "根层的常规排序和公式排序只能选择一种")
	}
	var tree ProjectHierarchyTree
	var err error
	if treeBinding == nil {
		tree, _, err = projectTreeViewDefinition(catalog.definition, input)
	} else {
		tree, err = resolveProjectTreeView(catalog.definition, SavedView{ViewInput: input, treeBinding: *treeBinding})
	}
	if err != nil {
		return err
	}
	if err := catalog.validateTreeLevels(tree, input.Tree); err != nil {
		return err
	}
	if err := catalog.validateSchedule(input.Schedule, tree, fields); err != nil {
		return err
	}
	return catalog.validateTreeCriteriaAudience(tree, input)
}

func (catalog viewCatalog) validateTreeCriteriaAudience(tree ProjectHierarchyTree, input ViewInput) error {
	for _, level := range input.Tree.Levels {
		criteria := ViewInput{TypeID: projectTreeLevelType(tree, level.Level), Visibility: input.Visibility,
			CriteriaAudience: input.CriteriaAudience, Filter: level.Filter, FormulaSort: level.FormulaSort}
		if err := catalog.validateCriteriaAudience(criteria); err != nil {
			return err
		}
	}
	return nil
}

func (catalog viewCatalog) validateTreeLevels(tree ProjectHierarchyTree, settings *ProjectTreeViewSettings) error {
	for _, level := range settings.Levels {
		typeID := projectTreeLevelType(tree, level.Level)
		kind, exists := catalog.types[typeID]
		if !exists {
			return invalid("invalid_tree_view_level", "子层须引用当前项目的工作项类型")
		}
		fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
		if err := validateViewColumns(level.Columns, fields); err != nil {
			return err
		}
		if err := validateViewFieldCriteria(ViewInput{TypeID: typeID, Filter: level.Filter, FormulaSort: level.FormulaSort}, fields); err != nil {
			return err
		}
	}
	return nil
}

func validateViewColumns(columns *[]string, fields map[string]Field) error {
	if columns == nil {
		return nil
	}
	for _, id := range *columns {
		if !projectViewSystemColumn(id) && fields[id].ID == "" {
			return invalid("unknown_view_column", "显示列必须属于所选工作项类型")
		}
	}
	return nil
}

func validateViewFieldCriteria(input ViewInput, fields map[string]Field) error {
	if err := normalizeViewFieldCriteria(&input); err != nil {
		return err
	}
	if sort := input.FormulaSort; sort != nil {
		field := fields[sort.FieldID]
		if field.Kind != formulaFieldKind || field.Formula == nil || !isFormulaResultKind(field.Formula.ResultKind) {
			return invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
		}
	}
	if filter := input.Filter; filter != nil {
		ids := collectRecordFilterFields(*filter, nil)
		filterFields := make(map[string]recordFilterField, len(ids))
		for _, id := range ids {
			field, exists := fields[id]
			if !exists {
				continue
			}
			definition := recordFilterField{kind: field.Kind, formula: field.Kind == formulaFieldKind}
			if definition.formula && field.Formula != nil && isFormulaResultKind(field.Formula.ResultKind) {
				definition.kind = field.Formula.ResultKind
			}
			for _, option := range field.Options {
				definition.options = append(definition.options, option.ID)
			}
			filterFields[id] = definition
		}
		// Compile only to validate types and operands. Runtime binds values and
		// evaluates the same criteria with the current consumer's permissions.
		_, err := recordFilterPredicateInMode(*filter, filterFields, func(any) string { return "$1" }, "true", recordFilterCandidate)
		return err
	}
	return nil
}
