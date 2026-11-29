package store

import (
	"slices"
	"strings"
)

func normalizeSpaceRelatedView(view *SpaceDetailRelatedView, seen map[string]bool) error {
	view.Name = strings.TrimSpace(view.Name)
	if !configIdentifier.MatchString(view.ID) || seen[view.ID] || !configText(view.Name, 120) {
		return invalid("invalid_space_related_view", "关联视图须包含有效且不重复的标识和名称")
	}
	if len(view.Sources) == 0 || len(view.Sources) > 8 {
		return invalid("invalid_space_related_view_sources", "关联视图须包含 1 至 8 个来源")
	}
	sources := make(map[string]SpaceDetailRelatedViewSource, len(view.Sources))
	for i := range view.Sources {
		source := &view.Sources[i]
		if err := normalizeSpaceRelatedViewSource(source); err != nil {
			return err
		}
		if _, duplicate := sources[source.ID]; duplicate {
			return invalid("invalid_space_related_view_sources", "同一关联视图内的来源标识不可重复")
		}
		sources[source.ID] = *source
	}
	return normalizeSpaceRelatedViewColumns(view.Columns, sources)
}

func normalizeSpaceRelatedViewSource(source *SpaceDetailRelatedViewSource) error {
	source.Name = strings.TrimSpace(source.Name)
	if !configIdentifier.MatchString(source.ID) || !configText(source.Name, 120) {
		return invalid("invalid_space_related_view_sources", "关联来源须包含有效的标识和名称")
	}
	if source.CrossSpaceFieldID != "" {
		if !configIdentifier.MatchString(source.CrossSpaceFieldID) || source.RelationID != "" || source.Direction != "" || source.Filter != nil {
			return invalid("invalid_space_related_view_sources", "跨空间关联来源须引用一个跨空间字段")
		}
		filter, err := normalizeCrossSpaceRelatedViewFilter(source.CrossSpaceFilter)
		if err != nil {
			return err
		}
		source.CrossSpaceFilter = filter
		return nil
	}
	if source.CrossSpaceFilter != nil || !configIdentifier.MatchString(source.RelationID) ||
		(source.Direction != recordLinkOutbound && source.Direction != recordLinkInbound) {
		return invalid("invalid_space_related_view_sources", "项目内关联来源须指定有效的关系和方向")
	}
	filter, err := normalizeRecordQueryFilter(source.Filter)
	if err != nil {
		return err
	}
	source.Filter = filter
	return nil
}

func normalizeSpaceRelatedViewColumns(columns []SpaceRelatedViewColumn, sources map[string]SpaceDetailRelatedViewSource) error {
	if len(columns) == 0 || len(columns) > 8 {
		return invalid("invalid_space_related_view_columns", "关联视图须包含 1 至 8 列")
	}
	standardKinds := make(map[string]bool)
	fieldColumnIDs := make(map[string]bool)
	for i := range columns {
		column := &columns[i]
		switch column.Kind {
		case "title", "status", "type", "project":
			if standardKinds[column.Kind] || column.AggregateFieldID != "" || column.ID != "" || column.Name != "" || column.FieldKind != "" || len(column.Mappings) != 0 {
				return invalid("invalid_space_related_view_columns", "关联视图的内置列不可包含自定义映射或重复出现")
			}
			standardKinds[column.Kind] = true
		case "field":
			column.Name = strings.TrimSpace(column.Name)
			if column.AggregateFieldID != "" || !configIdentifier.MatchString(column.ID) || fieldColumnIDs[column.ID] || !configText(column.Name, 120) ||
				reservedSpaceRelatedViewColumnID(column.ID) || !supportsRelatedViewField(column.FieldKind) ||
				len(column.Mappings) == 0 || len(column.Mappings) > len(sources) {
				return invalid("invalid_space_related_view_columns", "自定义列须有唯一标识、名称、摘要字段类型和来源映射")
			}
			if err := validateSpaceRelatedViewMappings(column.Mappings, sources); err != nil {
				return err
			}
			fieldColumnIDs[column.ID] = true
		case "aggregate":
			id := column.AggregateFieldID
			if !configIdentifier.MatchString(id) || reservedSpaceRelatedViewColumnID(id) || fieldColumnIDs[id] ||
				column.ID != "" || column.Name != "" || column.FieldKind != "" || len(column.Mappings) != 0 {
				return invalid("invalid_space_aggregate_field_reference", "聚合字段列须引用唯一的聚合字段标识")
			}
			fieldColumnIDs[id] = true
		default:
			return invalid("invalid_space_related_view_columns", "请选择有效的关联视图列类型")
		}
	}
	if !standardKinds["title"] {
		return invalid("invalid_space_related_view_columns", "关联视图须包含可打开工作项的名称列")
	}
	return nil
}

func reservedSpaceRelatedViewColumnID(id string) bool {
	switch id {
	case "title", "status", "type", "project":
		return true
	default:
		return false
	}
}

func validateSpaceRelatedViewMappings(mappings []SpaceRelatedViewColumnMapping, sources map[string]SpaceDetailRelatedViewSource) error {
	seen := make(map[string]bool, len(mappings))
	for _, mapping := range mappings {
		source, exists := sources[mapping.SourceID]
		if !exists || seen[mapping.SourceID] {
			return invalid("invalid_space_related_view_column_mapping", "自定义列在同一来源只能映射一个字段")
		}
		if source.CrossSpaceFieldID != "" {
			if mapping.FieldID != "" || !configIdentifier.MatchString(mapping.FieldKey) {
				return invalid("invalid_space_related_view_column_mapping", "跨空间来源的自定义列须使用有效的字段标识符")
			}
		} else if mapping.FieldKey != "" || !configIdentifier.MatchString(mapping.FieldID) {
			return invalid("invalid_space_related_view_column_mapping", "项目内来源的自定义列须使用对端字段 ID")
		}
		seen[mapping.SourceID] = true
	}
	return nil
}

func relatedViewEndpoint(source SpaceDetailRelatedViewSource, relation Relation) (string, string) {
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

func validateSpaceRelatedView(view SpaceDetailRelatedView, anchor SpaceType, relations map[string]Relation,
	bound map[string]map[string]bool, fields map[string]SpaceField) error {
	if len(view.Sources) == 0 {
		return invalid("invalid_space_related_view_sources", "关联视图须包含 1 至 8 个来源")
	}
	counterparts := make(map[string]string, len(view.Sources))
	for _, source := range view.Sources {
		if source.CrossSpaceFieldID != "" {
			if !hasRelatedViewCrossSpaceSlot(anchor, source.CrossSpaceFieldID) {
				return invalid("invalid_space_related_view_cross_space_field", "跨空间关联来源须引用所属类型在详情表单中启用的跨空间字段")
			}
			continue
		}
		relation := relations[source.RelationID]
		anchorID, counterpart := relatedViewEndpoint(source, relation)
		if relation.ID == "" || anchorID != anchor.ID {
			return invalid("invalid_space_related_view_relation", "关联来源的关系方向须与详情表单的工作项类型匹配")
		}
		if err := validateSpaceRelatedViewFilter(source.Filter, bound[counterpart], fields); err != nil {
			return err
		}
		counterparts[source.ID] = counterpart
	}
	for _, column := range view.Columns {
		for _, mapping := range column.Mappings {
			if counterpart := counterparts[mapping.SourceID]; counterpart != "" &&
				(!bound[counterpart][mapping.FieldID] || fields[mapping.FieldID].Kind != column.FieldKind) {
				return invalid("invalid_space_related_view_column_field", "自定义列须映射对端类型已绑定且与列类型一致的字段")
			}
		}
	}
	return nil
}

func validateSpaceRelatedViewFilter(filter *RecordQueryFilter, bound map[string]bool, fields map[string]SpaceField) error {
	if filter == nil {
		return nil
	}
	filterFields := make(map[string]recordFilterField)
	for _, id := range collectRecordFilterFields(*filter, nil) {
		field := fields[id]
		if !bound[id] || !supportsRelatedViewField(field.Kind) {
			return invalid("invalid_space_related_view_filter_field", "关联来源的筛选字段须为对端类型已绑定的摘要字段")
		}
		filterFields[id] = relatedViewFilterField(field.Kind, field.Options)
	}
	_, err := recordFilterPredicate(*filter, filterFields, func(any) string { return "$1" })
	return err
}

func relatedViewFilterField(kind string, options []Option) recordFilterField {
	field := recordFilterField{kind: kind}
	for _, option := range options {
		field.options = append(field.options, option.ID)
	}
	return field
}

// The record form exposes the layout and source selectors. The paged view
// supplies mapped columns after checking access to the returned rows.
func projectDetailRelatedViews(views []SpaceDetailRelatedView) []SpaceDetailRelatedView {
	result := slices.Clone(views)
	for i := range result {
		result[i].Sources = slices.Clone(result[i].Sources)
		for j := range result[i].Sources {
			result[i].Sources[j].Filter = nil
			result[i].Sources[j].CrossSpaceFilter = nil
		}
		result[i].Columns = slices.DeleteFunc(slices.Clone(result[i].Columns), func(column SpaceRelatedViewColumn) bool {
			return column.Kind == "field" || column.Kind == "aggregate"
		})
	}
	return result
}
