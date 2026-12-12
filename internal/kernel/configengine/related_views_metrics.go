package configengine

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"ones.local/backend/internal/contracts/crossspacecontract"
)

const MaxRelatedViewNameRunes = 120

func NormalizeProjectAggregateFields(fields []ProjectAggregateField) error {
	if len(fields) > 80 {
		return invalid("project_definition_limit", "项目定义最多包含 80 个聚合字段")
	}
	seen := make(map[string]bool, 2*len(fields))
	for i := range fields {
		field := &fields[i]
		if !registerProjectDefinition(seen, field.ID, field.Key, &field.Name) ||
			reservedProjectRelatedViewColumnID(field.ID) || !SupportsRelatedViewField(field.FieldKind) {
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

func ProjectAggregateFieldsByID(fields []ProjectAggregateField) map[string]ProjectAggregateField {
	return indexBy(fields, func(field ProjectAggregateField) string { return field.ID })
}

func ValidateProjectAggregateReferences(forms []ProjectForm, fields map[string]ProjectAggregateField) error {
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

func ValidateProjectAggregateFieldMappings(field ProjectAggregateField, types map[string]ProjectWorkItemType,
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
		return field.ID == slotID && slices.Contains(field.Contexts, CrossSpaceFieldDetail)
	})
}

func IsRelatedViewAggregateColumn(column ProjectRelatedViewColumn) bool {
	return column.Kind == "aggregate"
}

func ResolveProjectRelatedViewAggregateColumns(view ProjectDetailRelatedView, anchorTypeID string,
	relations map[string]Relation, fields map[string]ProjectAggregateField) (ProjectDetailRelatedView, error) {
	if !slices.ContainsFunc(view.Columns, IsRelatedViewAggregateColumn) {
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
		_, counterpart = RelatedViewEndpoint(source, relation)
	}
	for _, mapping := range mappings {
		if mapping.TypeID == counterpart {
			return ProjectRelatedViewColumnMapping{SourceID: source.ID, FieldID: mapping.FieldID}
		}
	}
	return ProjectRelatedViewColumnMapping{}
}

func invalidRelatedViewNameTemplate(message string) error {
	return invalid("invalid_project_related_view_name_template", message)
}

func validRelatedViewNameText(text string) bool {
	return text != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= MaxRelatedViewNameRunes &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

func ValidateRelatedViewNameTemplate(parts []ProjectRelatedViewNamePart) error {
	if parts == nil {
		return nil
	}
	if len(parts) == 0 || len(parts) > 12 {
		return invalidRelatedViewNameTemplate("名称模板须包含 1 至 12 个片段")
	}
	var hasReference bool
	for _, part := range parts {
		switch {
		case validRelatedViewNameText(part.Text) && !part.RecordTitle && part.FieldID == "":
		case part.Text == "" && part.RecordTitle && part.FieldID == "":
			hasReference = true
		case part.Text == "" && !part.RecordTitle && configIdentifier.MatchString(part.FieldID):
			hasReference = true
		default:
			return invalidRelatedViewNameTemplate("每个名称片段须指定有效的固定文本、当前工作项标题或当前工作项字段")
		}
	}
	if !hasReference {
		return invalidRelatedViewNameTemplate("名称模板须至少引用当前工作项标题或一个字段")
	}
	return nil
}

func supportsRelatedViewNameField(kind string) bool {
	return SupportsRelatedViewAnchorKind(kind) || kind == "select" || kind == "multi_select"
}

func invalidRelatedViewAnchorOperand() error {
	return invalidRecordFilter("当前工作项字段仅可用于同类型标量字段的相等比较，并且不能同时指定固定值")
}

func SupportsRelatedViewAnchorKind(kind string) bool {
	switch kind {
	case "text", "number", "percentage", "boolean", "date", "url":
		return true
	default:
		return false
	}
}

func ValidRelatedViewAnchorOperand(id, operator string, value json.RawMessage) bool {
	return configIdentifier.MatchString(id) && operator == "eq" && value == nil
}

func VisitRelatedViewLocalAnchorOperands(filter *RecordQueryFilter, visit func(*RecordQueryFilter)) {
	if filter == nil {
		return
	}
	if filter.AnchorFieldID != "" {
		visit(filter)
	}
	for i := range filter.All {
		VisitRelatedViewLocalAnchorOperands(&filter.All[i], visit)
	}
	for i := range filter.Any {
		VisitRelatedViewLocalAnchorOperands(&filter.Any[i], visit)
	}
}

func VisitRelatedViewCrossAnchorOperands(filter *CrossSpaceRelatedViewFilter, visit func(*CrossSpaceRelatedViewFilter)) {
	if filter == nil {
		return
	}
	if filter.AnchorFieldID != "" {
		visit(filter)
	}
	for i := range filter.All {
		VisitRelatedViewCrossAnchorOperands(&filter.All[i], visit)
	}
	for i := range filter.Any {
		VisitRelatedViewCrossAnchorOperands(&filter.Any[i], visit)
	}
}

func ValidateRelatedViewAnchorOperands(source ProjectDetailRelatedViewSource, anchorFields map[string]bool, fields map[string]ProjectField) error {
	valid := func(id, kind string) bool {
		return anchorFields[id] && SupportsRelatedViewAnchorKind(kind) && fields[id].Kind == kind
	}
	var bad bool
	VisitRelatedViewLocalAnchorOperands(source.Filter, func(filter *RecordQueryFilter) {
		bad = bad || !valid(filter.AnchorFieldID, fields[filter.FieldID].Kind)
	})
	VisitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *CrossSpaceRelatedViewFilter) {
		bad = bad || !valid(filter.AnchorFieldID, filter.FieldKind)
	})
	if bad {
		return invalidRelatedViewAnchorOperand()
	}
	return nil
}

func NormalizeCrossSpaceRelatedViewFilterWithAnchor(filter *CrossSpaceRelatedViewFilter, allowAnchor bool) (*CrossSpaceRelatedViewFilter, error) {
	return crossspacecontract.NormalizeRelatedViewFilter(filter, allowAnchor, crossspacecontract.RelatedViewFilterPolicy{
		SupportsField: SupportsRelatedViewField,
		SupportsAnchor: func(node CrossSpaceRelatedViewFilter) bool {
			return ValidRelatedViewAnchorOperand(node.AnchorFieldID, node.Operator, node.Value) && SupportsRelatedViewAnchorKind(node.FieldKind)
		},
		NormalizeValue: NormalizeRecordFilterValue,
		ValidateOperand: func(node CrossSpaceRelatedViewFilter) error {
			_, _, err := CrossSpaceRelatedFilterOperand(node)
			return err
		},
	})
}

func CrossSpaceRelatedFilterOperand(filter CrossSpaceRelatedViewFilter) (string, string, error) {
	field := RecordFilterField{Kind: filter.FieldKind}
	input := RecordQueryFilter{Operator: filter.Operator, Value: filter.Value}
	if (field.Kind != "select" && field.Kind != "multi_select") || filter.Operator == "is_empty" || filter.Operator == "is_set" {
		return RecordFilterOperand(input, field)
	}
	const optionLabelMax = 120
	if field.Kind == "select" && (filter.Operator == "eq" || filter.Operator == "ne") {
		var label string
		if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
			return "string", string(filter.Value), nil
		}
	}
	if field.Kind == "multi_select" {
		switch filter.Operator {
		case "eq", "ne":
			var labels []string
			if json.Unmarshal(filter.Value, &labels) == nil && labels != nil && !slices.ContainsFunc(labels, func(label string) bool {
				return !configText(label, optionLabelMax) || strings.TrimSpace(label) != label
			}) {
				return "array", string(filter.Value), nil
			}
		case "contains":
			var label string
			if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
				return "array", label, nil
			}
		}
	}
	return "", "", invalidRecordFilter("跨空间单选须比较选项名称，多选须比较选项名称列表或检查是否包含一个名称")
}

func NormalizeProjectRelatedView(view *ProjectDetailRelatedView, seen map[string]bool) error {
	view.Name = strings.TrimSpace(view.Name)
	if !configIdentifier.MatchString(view.ID) || seen[view.ID] || !configText(view.Name, MaxRelatedViewNameRunes) {
		return invalid("invalid_project_related_view", "关联视图须包含有效且不重复的标识和名称")
	}
	if err := ValidateRelatedViewNameTemplate(view.NameTemplate); err != nil {
		return err
	}
	if view.Mode == "tree" {
		if view.Tree == nil || view.Sources != nil || view.Columns != nil || view.DefaultOperations != nil || view.Collaborators != nil {
			return invalid("invalid_project_related_tree_view", "详情树须指定树设置，且不能配置列表来源、列、操作或协作者")
		}
		var err error
		view.Tree, err = NormalizeProjectTreeViewSettings(view.Tree, nil)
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
		if err := NormalizeProjectRelatedViewSource(source); err != nil {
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
	operations, err := NormalizeRecordRelatedViewOperations(RecordRelatedViewQuery{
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

func RelatedTreeViewInput(view ProjectDetailRelatedView, typeID string) ViewInput {
	return ViewInput{Name: view.Name, TypeID: typeID, Mode: "tree", Tree: view.Tree}
}

func ValidateProjectRelatedTreeView(view ProjectDetailRelatedView, typeID string, config *ProjectDefinition,
	bound map[string]bool, fields map[string]ProjectField,
) error {
	if err := validateProjectRelatedViewName(view, bound, fields); err != nil {
		return err
	}
	tree, _, err := ProjectTreeViewDefinition(config, RelatedTreeViewInput(view, typeID))
	if err != nil {
		return err
	}
	catalog := ViewCatalog{Definition: config, Types: indexBy(MaterializeProjectDefinition(*config).Types, func(kind Type) string { return kind.ID })}
	return catalog.validateTreeLevels(tree, view.Tree)
}

func cloneRelatedViewDefaultOperations(operations *RecordRelatedViewOperations, rewriteColumn func(string) string) *RecordRelatedViewOperations {
	if operations == nil {
		return nil
	}
	copied := *operations
	copied.Filter = CloneRecordFilter(copied.Filter, rewriteColumn)
	if rewriteColumn != nil {
		if copied.SortColumnID != "" {
			copied.SortColumnID = rewriteColumn(copied.SortColumnID)
		}
		if copied.GroupColumnID != "" {
			copied.GroupColumnID = rewriteColumn(copied.GroupColumnID)
		}
	}
	return &copied
}

func NormalizeProjectRelatedViewSource(source *ProjectDetailRelatedViewSource) error {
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
		filter, err := NormalizeCrossSpaceRelatedViewFilterWithAnchor(source.CrossSpaceFilter, true)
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
		(source.Direction != RecordLinkOutbound && source.Direction != RecordLinkInbound) {
		return invalid("invalid_project_related_view_sources", "项目内关联来源须指定有效的关系和方向")
	}
	filter, err := NormalizeRecordQueryFilterWithAnchor(source.Filter, true)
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
				reservedProjectRelatedViewColumnID(column.ID) || !SupportsRelatedViewField(column.FieldKind) ||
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

func RelatedViewEndpoint(source ProjectDetailRelatedViewSource, relation Relation) (string, string) {
	if source.Direction == RecordLinkInbound {
		return relation.TargetTypeID, relation.SourceTypeID
	}
	return relation.SourceTypeID, relation.TargetTypeID
}

func SupportsRelatedViewField(kind string) bool {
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

func ValidateProjectRelatedView(view ProjectDetailRelatedView, anchor ProjectWorkItemType, types map[string]ProjectWorkItemType, relations map[string]Relation,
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
		if err := ValidateRelatedViewAnchorOperands(source, bound[anchor.ID], fields); err != nil {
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
			anchorID, counterpart = RelatedViewEndpoint(source, relation)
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
	filterFields := make(map[string]RecordFilterField)
	for _, id := range CollectRecordFilterFields(*filter, nil) {
		field := fields[id]
		if !bound[id] || !SupportsRelatedViewField(field.Kind) {
			return invalid("invalid_project_related_view_filter_field", "关联来源的筛选字段须为对端类型已绑定的摘要字段")
		}
		filterFields[id] = RelatedViewFilterField(field.Kind, field.Options)
	}
	_, err := RecordFilterPredicateInMode(*filter, filterFields, func(any) string { return "$1" }, "true", RecordFilterNative)
	return err
}

func ValidateProjectRelatedViewDefaultOperations(view ProjectDetailRelatedView) error {
	operations := view.DefaultOperations
	if operations == nil {
		return nil
	}
	columns, err := RecordRelatedViewOperationsColumns(*operations, ConfiguredRelatedViewColumns(view.Columns))
	if err != nil || operations.Filter == nil {
		return err
	}
	byID := make(map[string]RelatedViewOperationColumn, len(columns))
	for _, column := range columns {
		byID[column.ID] = column
	}
	_, err = RelatedViewMappedFilter(*operations.Filter, byID, func(any) string { return "$1" })
	return err
}

func RelatedViewFilterField(kind string, options []Option) RecordFilterField {
	field := RecordFilterField{Kind: kind}
	for _, option := range options {
		field.Options = append(field.Options, option.ID)
	}
	return field
}

func RelatedViewColumnDescriptor(column ProjectRelatedViewColumn, position int) RecordRelatedViewColumn {
	if column.Kind == "field" {
		return RecordRelatedViewColumn{ID: column.ID, Kind: column.Kind, Name: column.Name, Position: position, FieldKind: column.FieldKind}
	}
	name := map[string]string{"title": "工作项名称", "status": "状态", "type": "工作项类型", "project": "所属项目"}[column.Kind]
	return RecordRelatedViewColumn{ID: column.Kind, Kind: column.Kind, Name: name, Position: position}
}

func ConfiguredRelatedViewColumns(definitions []ProjectRelatedViewColumn) []RecordRelatedViewColumn {
	columns := make([]RecordRelatedViewColumn, len(definitions))
	for i, column := range definitions {
		columns[i] = RelatedViewColumnDescriptor(column, i)
	}
	return columns
}

func NormalizeRecordRelatedViewOperations(input RecordRelatedViewQuery) (RecordRelatedViewOperations, error) {
	filter, err := NormalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return RecordRelatedViewOperations{}, err
	}
	if (input.GroupColumnID != "" && !configIdentifier.MatchString(input.GroupColumnID)) ||
		(input.SortColumnID != "" && !configIdentifier.MatchString(input.SortColumnID)) {
		return RecordRelatedViewOperations{}, invalidRelatedViewOperationColumn()
	}
	direction := input.SortDirection
	if input.SortColumnID != "" && direction == "" {
		direction = "asc"
	}
	if (input.SortColumnID == "" && direction != "") || (direction != "" && direction != "asc" && direction != "desc") {
		return RecordRelatedViewOperations{}, invalid("invalid_related_view_sort", "请选择有效的关联视图排序方向")
	}
	return RecordRelatedViewOperations{Filter: filter, SortColumnID: input.SortColumnID, SortDirection: direction, GroupColumnID: input.GroupColumnID}, nil
}

func invalidRelatedViewOperationColumn() error {
	return invalid("invalid_related_view_column", "关联视图中没有可用于当前操作的列")
}

type RelatedViewOperationColumn struct {
	ID, Alias, Kind string
	Mapped          bool
}

func (column RelatedViewOperationColumn) Raw() string      { return column.Alias + "_raw" }
func (column RelatedViewOperationColumn) Value() string    { return column.Alias + "_value" }
func (column RelatedViewOperationColumn) Readable() string { return column.Alias + "_readable" }

func RecordRelatedViewOperationsColumns(operations RecordRelatedViewOperations, available []RecordRelatedViewColumn) ([]RelatedViewOperationColumn, error) {
	var ids []string
	if operations.Filter != nil {
		ids = CollectRecordFilterFields(*operations.Filter, nil)
	}
	for _, id := range []string{operations.SortColumnID, operations.GroupColumnID} {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	columns := make([]RelatedViewOperationColumn, 0, len(ids))
	for i, id := range ids {
		index := slices.IndexFunc(available, func(column RecordRelatedViewColumn) bool { return column.ID == id })
		if index < 0 {
			return nil, invalidRelatedViewOperationColumn()
		}
		definition := available[index]
		kind := definition.FieldKind
		if definition.Kind != "field" {
			kind = "text"
		}
		columns = append(columns, RelatedViewOperationColumn{ID: id, Alias: "mapped_" + strconv.Itoa(i), Kind: kind, Mapped: definition.Kind == "field"})
	}
	return columns, nil
}

func RelatedViewMappedFilter(filter RecordQueryFilter, columns map[string]RelatedViewOperationColumn, bind func(any) string) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, join := filter.All, " AND "
		if filter.Any != nil {
			children, join = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for _, child := range children {
			predicate, err := RelatedViewMappedFilter(child, columns, bind)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, join) + ")", nil
	}
	column := columns[filter.FieldID]
	kind, operand, err := CrossSpaceRelatedFilterOperand(CrossSpaceRelatedViewFilter{FieldKind: column.Kind, Operator: filter.Operator, Value: filter.Value})
	if err != nil {
		return "", err
	}
	value := column.Value()
	if filter.Operator == "is_empty" || filter.Operator == "is_set" {
		value = column.Raw()
	}
	test := RecordFilterValuePredicate(column.Kind, filter.Operator, kind, value, "("+value+" #>> '{}')", operand, bind)
	return "(" + column.Readable() + " AND (" + test + "))", nil
}
