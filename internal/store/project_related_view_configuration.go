package store

import (
	"slices"
	"strings"
)

func normalizeProjectRelatedView(view *ProjectDetailRelatedView, seen map[string]bool) error {
	view.Name = strings.TrimSpace(view.Name)
	if !configIdentifier.MatchString(view.ID) || seen[view.ID] || !configText(view.Name, maxRelatedViewNameRunes) {
		return invalid("invalid_project_related_view", "关联视图须包含有效且不重复的标识和名称")
	}
	if err := validateRelatedViewNameTemplate(view.NameTemplate); err != nil {
		return err
	}
	if view.Mode == "tree" {
		if view.Tree == nil || view.Sources != nil || view.Columns != nil || view.DefaultOperations != nil || view.Collaborators != nil {
			return invalid("invalid_project_related_tree_view", "详情树须指定树设置，且不能配置列表来源、列、操作或协作者")
		}
		var err error
		view.Tree, err = normalizeProjectTreeViewSettings(view.Tree, nil)
		return err
	}
	if view.Mode != "" || view.Tree != nil {
		return invalid("invalid_project_related_tree_view", "详情关联视图只能在树模式下使用树设置")
	}
	if len(view.Sources) == 0 || len(view.Sources) > 8 {
		return invalid("invalid_project_related_view_sources", "关联视图须包含 1 至 8 个来源")
	}
	sources := make(map[string]ProjectDetailRelatedViewSource, len(view.Sources))
	for i := range view.Sources {
		source := &view.Sources[i]
		if err := normalizeProjectRelatedViewSource(source); err != nil {
			return err
		}
		if _, duplicate := sources[source.ID]; duplicate {
			return invalid("invalid_project_related_view_sources", "同一关联视图内的来源标识不可重复")
		}
		sources[source.ID] = *source
	}
	if err := normalizeProjectRelatedViewColumns(view.Columns, sources); err != nil {
		return err
	}
	if collaborators := view.Collaborators; collaborators != nil {
		if !validDefinitionIDs(collaborators.RoleIDs, 80) {
			return invalid("invalid_project_related_view_collaborators", "关联视图协作者角色须有效且不重复")
		}
		collaborators.RoleIDs = slices.Sorted(slices.Values(collaborators.RoleIDs))
	}
	if view.DefaultOperations == nil {
		return nil
	}
	defaults := view.DefaultOperations
	operations, err := normalizeRecordRelatedViewOperations(RecordRelatedViewQuery{
		Filter: defaults.Filter, SortColumnID: defaults.SortColumnID, SortDirection: defaults.SortDirection, GroupColumnID: defaults.GroupColumnID,
	})
	if err != nil {
		return err
	}
	view.DefaultOperations = nil
	if operations.Active() {
		view.DefaultOperations = &operations
	}
	return nil
}

func relatedTreeViewInput(view ProjectDetailRelatedView, typeID string) ViewInput {
	return ViewInput{Name: view.Name, TypeID: typeID, Mode: "tree", Tree: view.Tree}
}

func validateProjectRelatedTreeView(view ProjectDetailRelatedView, typeID string, config *ProjectDefinition,
	bound map[string]bool, fields map[string]ProjectField,
) error {
	if err := validateProjectRelatedViewName(view, bound, fields); err != nil {
		return err
	}
	tree, _, err := projectTreeViewDefinition(config, relatedTreeViewInput(view, typeID))
	if err != nil {
		return err
	}
	catalog := viewCatalog{definition: config, types: indexBy(materializeProjectDefinition(*config).Types, func(kind Type) string { return kind.ID })}
	return catalog.validateTreeLevels(tree, view.Tree)
}

func cloneRelatedViewDefaultOperations(operations *RecordRelatedViewOperations, rewriteColumn func(string) string) *RecordRelatedViewOperations {
	if operations == nil {
		return nil
	}
	copy := *operations
	copy.Filter = cloneRecordFilter(copy.Filter, rewriteColumn)
	if rewriteColumn != nil {
		if copy.SortColumnID != "" {
			copy.SortColumnID = rewriteColumn(copy.SortColumnID)
		}
		if copy.GroupColumnID != "" {
			copy.GroupColumnID = rewriteColumn(copy.GroupColumnID)
		}
	}
	return &copy
}

func normalizeProjectRelatedViewSource(source *ProjectDetailRelatedViewSource) error {
	source.Name = strings.TrimSpace(source.Name)
	if !configIdentifier.MatchString(source.ID) || !configText(source.Name, 120) {
		return invalid("invalid_project_related_view_sources", "关联来源须包含有效的标识和名称")
	}
	if !validDefinitionIDs(source.WorkflowIDs, 80) {
		return invalidProjectRelatedViewWorkflows()
	}
	source.WorkflowIDs = slices.Sorted(slices.Values(source.WorkflowIDs))
	if source.CrossSpaceFieldID != "" {
		if !configIdentifier.MatchString(source.CrossSpaceFieldID) || source.TypeID != "" || source.RelationID != "" || source.Direction != "" || source.Filter != nil {
			return invalid("invalid_project_related_view_sources", "跨空间关联来源须引用一个跨空间字段")
		}
		filter, err := normalizeCrossSpaceRelatedViewFilterWithAnchor(source.CrossSpaceFilter, true)
		if err != nil {
			return err
		}
		source.CrossSpaceFilter = filter
		return nil
	}
	if source.TypeID != "" {
		if !configIdentifier.MatchString(source.TypeID) || source.RelationID != "" || source.Direction != "" || source.CrossSpaceFilter != nil {
			return invalid("invalid_project_related_view_sources", "项目内类型来源须仅指定一个工作项类型")
		}
	} else if source.CrossSpaceFilter != nil || !configIdentifier.MatchString(source.RelationID) ||
		(source.Direction != recordLinkOutbound && source.Direction != recordLinkInbound) {
		return invalid("invalid_project_related_view_sources", "项目内关联来源须指定有效的关系和方向")
	}
	filter, err := normalizeRecordQueryFilterWithAnchor(source.Filter, true)
	if err != nil {
		return err
	}
	source.Filter = filter
	return nil
}

func normalizeProjectRelatedViewColumns(columns []ProjectRelatedViewColumn, sources map[string]ProjectDetailRelatedViewSource) error {
	if len(columns) == 0 || len(columns) > 8 {
		return invalid("invalid_project_related_view_columns", "关联视图须包含 1 至 8 列")
	}
	standardKinds := make(map[string]bool)
	fieldColumnIDs := make(map[string]bool)
	for i := range columns {
		column := &columns[i]
		switch column.Kind {
		case "title", "status", "type", "project":
			if standardKinds[column.Kind] || column.AggregateFieldID != "" || column.ID != "" || column.Name != "" || column.FieldKind != "" || len(column.Mappings) != 0 {
				return invalid("invalid_project_related_view_columns", "关联视图的内置列不可包含自定义映射或重复出现")
			}
			standardKinds[column.Kind] = true
		case "field":
			column.Name = strings.TrimSpace(column.Name)
			if column.AggregateFieldID != "" || !configIdentifier.MatchString(column.ID) || fieldColumnIDs[column.ID] || !configText(column.Name, 120) ||
				reservedProjectRelatedViewColumnID(column.ID) || !supportsRelatedViewField(column.FieldKind) ||
				len(column.Mappings) == 0 || len(column.Mappings) > len(sources) {
				return invalid("invalid_project_related_view_columns", "自定义列须有唯一标识、名称、摘要字段类型和来源映射")
			}
			if err := validateProjectRelatedViewMappings(column.Mappings, sources); err != nil {
				return err
			}
			fieldColumnIDs[column.ID] = true
		case "aggregate":
			id := column.AggregateFieldID
			if !configIdentifier.MatchString(id) || reservedProjectRelatedViewColumnID(id) || fieldColumnIDs[id] ||
				column.ID != "" || column.Name != "" || column.FieldKind != "" || len(column.Mappings) != 0 {
				return invalid("invalid_project_aggregate_field_reference", "聚合字段列须引用唯一的聚合字段标识")
			}
			fieldColumnIDs[id] = true
		default:
			return invalid("invalid_project_related_view_columns", "请选择有效的关联视图列类型")
		}
	}
	if !standardKinds["title"] {
		return invalid("invalid_project_related_view_columns", "关联视图须包含可打开工作项的名称列")
	}
	return nil
}

func reservedProjectRelatedViewColumnID(id string) bool {
	switch id {
	case "title", "status", "type", "project":
		return true
	default:
		return false
	}
}

func validateProjectRelatedViewMappings(mappings []ProjectRelatedViewColumnMapping, sources map[string]ProjectDetailRelatedViewSource) error {
	seen := make(map[string]bool, len(mappings))
	for _, mapping := range mappings {
		source, exists := sources[mapping.SourceID]
		if !exists || seen[mapping.SourceID] {
			return invalid("invalid_project_related_view_column_mapping", "自定义列在同一来源只能映射一个字段")
		}
		if source.CrossSpaceFieldID != "" {
			if mapping.FieldID != "" || !configIdentifier.MatchString(mapping.FieldKey) {
				return invalid("invalid_project_related_view_column_mapping", "跨空间来源的自定义列须使用有效的字段标识符")
			}
		} else if mapping.FieldKey != "" || !configIdentifier.MatchString(mapping.FieldID) {
			return invalid("invalid_project_related_view_column_mapping", "项目内来源的自定义列须使用对端字段 ID")
		}
		seen[mapping.SourceID] = true
	}
	return nil
}

func relatedViewEndpoint(source ProjectDetailRelatedViewSource, relation Relation) (string, string) {
	if source.Direction == recordLinkInbound {
		return relation.TargetTypeID, relation.SourceTypeID
	}
	return relation.SourceTypeID, relation.TargetTypeID
}

func supportsRelatedViewField(kind string) bool {
	switch kind {
	case "text", "number", "boolean", "select", "multi_select", "date", "date_range", "percentage", "url", "tags":
		return true
	default:
		return false
	}
}

func invalidProjectRelatedViewWorkflows() error {
	return invalid("invalid_project_related_view_workflows", "关联来源须指定有效且不重复的对端工作流")
}

func validateProjectRelatedView(view ProjectDetailRelatedView, anchor ProjectWorkItemType, types map[string]ProjectWorkItemType, relations map[string]Relation,
	bound map[string]map[string]bool, fields map[string]ProjectField) error {
	if err := validateProjectRelatedViewName(view, bound[anchor.ID], fields); err != nil {
		return err
	}
	if len(view.Sources) == 0 {
		return invalid("invalid_project_related_view_sources", "关联视图须包含 1 至 8 个来源")
	}
	if collaborators := view.Collaborators; collaborators != nil && slices.ContainsFunc(collaborators.RoleIDs, func(id string) bool {
		return !slices.Contains(anchor.RoleIDs, id)
	}) {
		return invalid("invalid_project_related_view_collaborators", "关联视图协作者角色须绑定到详情表单所属的工作项类型")
	}
	counterparts := make(map[string]string, len(view.Sources))
	for _, source := range view.Sources {
		if err := validateRelatedViewAnchorOperands(source, bound[anchor.ID], fields); err != nil {
			return err
		}
		if source.CrossSpaceFieldID != "" {
			if !hasRelatedViewCrossSpaceSlot(anchor, source.CrossSpaceFieldID) {
				return invalid("invalid_project_related_view_cross_space_field", "跨空间关联来源须引用所属类型在详情表单中启用的跨空间字段")
			}
			continue
		}
		counterpart := source.TypeID
		if counterpart == "" {
			relation := relations[source.RelationID]
			var anchorID string
			anchorID, counterpart = relatedViewEndpoint(source, relation)
			if relation.ID == "" || anchorID != anchor.ID {
				return invalid("invalid_project_related_view_relation", "关联来源的关系方向须与详情表单的工作项类型匹配")
			}
		} else if _, exists := types[counterpart]; !exists {
			return invalid("invalid_project_related_view_type", "类型来源须引用同一配置中已定义的工作项类型")
		}
		if slices.ContainsFunc(source.WorkflowIDs, func(id string) bool { return !slices.Contains(types[counterpart].WorkflowIDs, id) }) {
			return invalidProjectRelatedViewWorkflows()
		}
		if err := validateProjectRelatedViewFilter(source.Filter, bound[counterpart], fields); err != nil {
			return err
		}
		counterparts[source.ID] = counterpart
	}
	for _, column := range view.Columns {
		for _, mapping := range column.Mappings {
			if counterpart := counterparts[mapping.SourceID]; counterpart != "" &&
				(!bound[counterpart][mapping.FieldID] || fields[mapping.FieldID].Kind != column.FieldKind) {
				return invalid("invalid_project_related_view_column_field", "自定义列须映射对端类型已绑定且与列类型一致的字段")
			}
		}
	}
	return nil
}

func validateProjectRelatedViewName(view ProjectDetailRelatedView, bound map[string]bool, fields map[string]ProjectField) error {
	for _, part := range view.NameTemplate {
		if id := part.FieldID; id != "" && (!bound[id] || !supportsRelatedViewNameField(fields[id].Kind)) {
			return invalidRelatedViewNameTemplate("名称引用的字段须绑定到详情表单所属类型，且字段类型须支持名称显示")
		}
	}
	return nil
}

func validateProjectRelatedViewFilter(filter *RecordQueryFilter, bound map[string]bool, fields map[string]ProjectField) error {
	if filter == nil {
		return nil
	}
	filterFields := make(map[string]recordFilterField)
	for _, id := range collectRecordFilterFields(*filter, nil) {
		field := fields[id]
		if !bound[id] || !supportsRelatedViewField(field.Kind) {
			return invalid("invalid_project_related_view_filter_field", "关联来源的筛选字段须为对端类型已绑定的摘要字段")
		}
		filterFields[id] = relatedViewFilterField(field.Kind, field.Options)
	}
	_, err := recordFilterPredicate(*filter, filterFields, func(any) string { return "$1" })
	return err
}

// Aggregate references have already been resolved to the same column descriptors used by runtime reads.
func validateProjectRelatedViewDefaultOperations(view ProjectDetailRelatedView) error {
	operations := view.DefaultOperations
	if operations == nil {
		return nil
	}
	columns, err := recordRelatedViewOperationsColumns(*operations, configuredRelatedViewColumns(view.Columns))
	if err != nil || operations.Filter == nil {
		return err
	}
	byID := make(map[string]relatedViewOperationColumn, len(columns))
	for _, column := range columns {
		byID[column.id] = column
	}
	_, err = relatedViewMappedFilter(*operations.Filter, byID, func(any) string { return "$1" })
	return err
}

func relatedViewFilterField(kind string, options []Option) recordFilterField {
	field := recordFilterField{kind: kind}
	for _, option := range options {
		field.options = append(field.options, option.ID)
	}
	return field
}
