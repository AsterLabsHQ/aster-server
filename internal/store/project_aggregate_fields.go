package store

import "slices"

func normalizeProjectAggregateFields(fields []ProjectAggregateField) error {
	if len(fields) > 80 {
		return invalid("project_definition_limit", "项目定义最多包含 80 个聚合字段")
	}
	seen := make(map[string]bool, 2*len(fields))
	for i := range fields {
		field := &fields[i]
		if !registerProjectDefinition(seen, field.ID, field.Key, &field.Name) ||
			reservedProjectRelatedViewColumnID(field.ID) || !supportsRelatedViewField(field.FieldKind) {
			return invalid("invalid_project_aggregate_field", "聚合字段须包含有效且唯一的标识和键、名称及摘要字段类型")
		}
		if len(field.Mappings) == 0 || len(field.Mappings) > 80 {
			return invalid("invalid_project_aggregate_field_mapping", "聚合字段须包含 1 至 80 个映射")
		}
		localTypes := make(map[string]bool)
		crossSlots := make(map[[2]string]bool)
		for _, mapping := range field.Mappings {
			if mapping.AnchorTypeID != "" || mapping.CrossSpaceFieldID != "" || mapping.FieldKey != "" {
				key := [2]string{mapping.AnchorTypeID, mapping.CrossSpaceFieldID}
				if mapping.TypeID != "" || mapping.FieldID != "" || !configIdentifier.MatchString(mapping.AnchorTypeID) ||
					!configIdentifier.MatchString(mapping.CrossSpaceFieldID) || !configIdentifier.MatchString(mapping.FieldKey) || crossSlots[key] {
					return invalid("invalid_project_aggregate_field_mapping", "同一聚合字段在每个跨空间槽位只能映射一个有效的对端字段键")
				}
				crossSlots[key] = true
				continue
			}
			if !configIdentifier.MatchString(mapping.TypeID) || !configIdentifier.MatchString(mapping.FieldID) || localTypes[mapping.TypeID] {
				return invalid("invalid_project_aggregate_field_mapping", "同一聚合字段在每个项目内工作项类型只能映射一个有效的字段")
			}
			localTypes[mapping.TypeID] = true
		}
	}
	return nil
}

func projectAggregateFieldsByID(fields []ProjectAggregateField) map[string]ProjectAggregateField {
	return indexBy(fields, func(field ProjectAggregateField) string { return field.ID })
}

func validateProjectAggregateReferences(forms []ProjectForm, fields map[string]ProjectAggregateField) error {
	for _, form := range forms {
		if form.DetailLayout == nil {
			continue
		}
		for _, tab := range form.DetailLayout.Tabs {
			for _, view := range tab.RelatedViews {
				for _, column := range view.Columns {
					if column.Kind == "aggregate" && fields[column.AggregateFieldID].ID == "" {
						return invalid("invalid_project_aggregate_field_reference", "关联视图须引用当前配置中已定义的聚合字段")
					}
				}
			}
		}
	}
	return nil
}

func validateProjectAggregateFieldMappings(field ProjectAggregateField, types map[string]ProjectWorkItemType,
	bound map[string]map[string]bool, fields map[string]ProjectField) error {
	for _, mapping := range field.Mappings {
		if mapping.AnchorTypeID != "" {
			if !hasRelatedViewCrossSpaceSlot(types[mapping.AnchorTypeID], mapping.CrossSpaceFieldID) {
				return invalid("invalid_project_aggregate_field_mapping", "聚合字段的跨空间映射须引用所属类型在详情表单中启用的跨空间字段")
			}
			continue
		}
		if !bound[mapping.TypeID][mapping.FieldID] || fields[mapping.FieldID].Kind != field.FieldKind {
			return invalid("invalid_project_aggregate_field_mapping", "聚合字段须映射工作项类型已绑定且类型一致的字段")
		}
	}
	return nil
}

func hasRelatedViewCrossSpaceSlot(anchor ProjectWorkItemType, slotID string) bool {
	return slices.ContainsFunc(anchor.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool {
		return field.ID == slotID && slices.Contains(field.Contexts, crossSpaceFieldDetail)
	})
}

func isRelatedViewAggregateColumn(column ProjectRelatedViewColumn) bool {
	return column.Kind == "aggregate"
}

func resolveProjectRelatedViewAggregateColumns(view ProjectDetailRelatedView, anchorTypeID string,
	relations map[string]Relation, fields map[string]ProjectAggregateField) (ProjectDetailRelatedView, error) {
	if !slices.ContainsFunc(view.Columns, isRelatedViewAggregateColumn) {
		return view, nil
	}
	view.Columns = slices.Clone(view.Columns)
	for i, column := range view.Columns {
		if column.Kind != "aggregate" {
			continue
		}
		field, exists := fields[column.AggregateFieldID]
		if !exists {
			return ProjectDetailRelatedView{}, invalid("invalid_project_aggregate_field_reference", "关联视图须引用当前配置中已定义的聚合字段")
		}
		mappings := make([]ProjectRelatedViewColumnMapping, 0, len(view.Sources))
		for _, source := range view.Sources {
			mapping := aggregateColumnMapping(source, anchorTypeID, relations[source.RelationID], field.Mappings)
			if mapping.SourceID != "" {
				mappings = append(mappings, mapping)
			}
		}
		if len(mappings) == 0 {
			return ProjectDetailRelatedView{}, invalid("invalid_project_aggregate_field_reference", "关联视图的聚合字段须至少匹配一个来源")
		}
		view.Columns[i] = ProjectRelatedViewColumn{Kind: "field", ID: field.ID, Name: field.Name, FieldKind: field.FieldKind, Mappings: mappings}
	}
	return view, nil
}

func aggregateColumnMapping(source ProjectDetailRelatedViewSource, anchorTypeID string, relation Relation,
	mappings []ProjectAggregateFieldMapping) ProjectRelatedViewColumnMapping {
	if source.CrossSpaceFieldID != "" {
		for _, mapping := range mappings {
			if mapping.AnchorTypeID == anchorTypeID && mapping.CrossSpaceFieldID == source.CrossSpaceFieldID {
				return ProjectRelatedViewColumnMapping{SourceID: source.ID, FieldKey: mapping.FieldKey}
			}
		}
		return ProjectRelatedViewColumnMapping{}
	}
	counterpart := source.TypeID
	if counterpart == "" {
		_, counterpart = relatedViewEndpoint(source, relation)
	}
	for _, mapping := range mappings {
		if mapping.TypeID == counterpart {
			return ProjectRelatedViewColumnMapping{SourceID: source.ID, FieldID: mapping.FieldID}
		}
	}
	return ProjectRelatedViewColumnMapping{}
}
