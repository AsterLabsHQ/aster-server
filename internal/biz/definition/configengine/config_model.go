package configengine

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	ParticipantsRecordVisibility = "participants"
	CompoundFieldKind            = "compound"
	MaxCompoundChildren          = 16
	MaxCompoundFieldRows         = 50
	MaxFieldHelpLinks            = 8
	MaxOptionDepth               = configmodel.MaxOptionDepth
	MaxNumberFormatDecimals      = 6
	MaxNumberFormatUnitRunes     = 16
)

func DefaultWorkflow() *Workflow {
	return &Workflow{
		InitialStatusID: "todo",
		Statuses: []WorkflowStatus{
			{ID: "todo", Name: "待开始", Category: "todo"},
			{ID: "in_progress", Name: "进行中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []WorkflowTransition{
			{From: "todo", To: "in_progress"},
			{From: "in_progress", To: "todo"},
			{From: "in_progress", To: "done"},
			{From: "done", To: "in_progress"},
		},
	}
}

func EntityTypeUnrestricted(kind Type) bool {
	return (kind.Visibility == "" || kind.Visibility == "project") && len(kind.ReadGroupIDs) == 0 && len(kind.VisibilityRules) == 0
}

func NormalizeRecordVisibility(visibility string) (string, error) {
	switch visibility {
	case "", "project":
		return "", nil
	case ParticipantsRecordVisibility:
		return visibility, nil
	default:
		return "", invalid("invalid_record_visibility", "工作项可见性须为项目内可见或仅参与人员可见")
	}
}

func NormalizeFieldAccessRoles(read, write []string) ([]string, []string, error) {
	if !validDefinitionIDs(read, 80) || !validDefinitionIDs(write, 80) {
		return nil, nil, invalid("invalid_field_access_roles", "字段读写角色无效、重复或超出上限")
	}
	return slices.Sorted(slices.Values(read)), slices.Sorted(slices.Values(write)), nil
}

func NormalizePermissionGroupIDs(ids []string) ([]string, error) {
	if !validDefinitionIDs(ids, 80) {
		return nil, invalid("invalid_permission_group_references", "权限组须使用有效且不重复的标识，最多 80 个")
	}
	return slices.Sorted(slices.Values(ids)), nil
}

func NormalizeFieldAccessGroups(read, write []string) ([]string, []string, error) {
	read, err := NormalizePermissionGroupIDs(read)
	if err != nil {
		return nil, nil, err
	}
	write, err = NormalizePermissionGroupIDs(write)
	return read, write, err
}

func NormalizeConfigWithCatalog(config ProjectConfig, definition *ProjectDefinition) (ProjectConfig, error) {
	if config.Types == nil {
		config.Types = []Type{}
	}
	if config.Modules == nil {
		config.Modules = []Module{}
	}
	if config.Relations == nil {
		config.Relations = []Relation{}
	}
	if len(config.Types) > 80 || len(config.Relations) > 150 {
		return ProjectConfig{}, invalid("invalid_config", "项目最多可设置 80 种工作项类型和 150 种关系")
	}
	typeIDs := make(map[string]Type, len(config.Types))
	typeKeys := make(map[string]bool, len(config.Types))
	var rollups map[string]ProjectRollup
	if definition != nil {
		rollups = indexBy(definition.Rollups, func(rollup ProjectRollup) string { return rollup.ID })
	}
	for index := range config.Types {
		kind := &config.Types[index]
		kind.Name = strings.TrimSpace(kind.Name)
		if _, exists := typeIDs[kind.ID]; exists || typeKeys[kind.Key] ||
			!configIdentifier.MatchString(kind.ID) || !configIdentifier.MatchString(kind.Key) || !configText(kind.Name, 120) {
			return ProjectConfig{}, invalid("invalid_type", "工作项类型的标识、键和名称无效或重复")
		}
		if err := ValidateWorkTimeTracking(kind.WorkTimeTracking); err != nil {
			return ProjectConfig{}, err
		}
		if err := NormalizeFields(kind); err != nil {
			return ProjectConfig{}, err
		}
		if err := ValidateProjectOverallSchedule(*kind, definition); err != nil {
			return ProjectConfig{}, err
		}
		var reasonErr error
		kind.TerminationReasons, reasonErr = NormalizeTerminationReasons(kind.TerminationReasons)
		if reasonErr != nil {
			return ProjectConfig{}, reasonErr
		}
		var sprintErr error
		kind.Sprint, sprintErr = NormalizeSprintSettings(kind.Sprint)
		if sprintErr != nil {
			return ProjectConfig{}, sprintErr
		}
		var formulaErr error
		formulaexpr.ValidateFieldsWithRollups(kind.Fields, rollups, kind.ID, func(_ Field, err error) bool { formulaErr = err; return true })
		if formulaErr != nil {
			return ProjectConfig{}, formulaErr
		}
		if err := normalizeProjectTypeAccess(kind); err != nil {
			return ProjectConfig{}, err
		}
		if kind.Workflow == nil {
			kind.Workflow = DefaultWorkflow()
		}
		if err := NormalizeWorkflow(kind.Workflow); err != nil {
			return ProjectConfig{}, err
		}
		typeIDs[kind.ID] = *kind
		typeKeys[kind.Key] = true
	}
	if err := NormalizeModules(config.Modules, typeIDs); err != nil {
		return ProjectConfig{}, err
	}
	var err error
	config.RecordNumberSeries, err = NormalizeRecordNumberSeries(config.RecordNumberSeries, typeIDs)
	if err != nil {
		return ProjectConfig{}, err
	}
	relationIDs := make(map[string]Relation, len(config.Relations))
	for index := range config.Relations {
		relation := &config.Relations[index]
		relation.Name, relation.ReverseName = strings.TrimSpace(relation.Name), strings.TrimSpace(relation.ReverseName)
		_, sourceOK := typeIDs[relation.SourceTypeID]
		target, targetOK := typeIDs[relation.TargetTypeID]
		if !configIdentifier.MatchString(relation.ID) || relationIDs[relation.ID].ID != "" || !sourceOK || !targetOK ||
			!configText(relation.Name, 120) || !configText(relation.ReverseName, 120) ||
			(relation.SourceMax != nil && (*relation.SourceMax < 1 || *relation.SourceMax > 10000)) ||
			(relation.TargetMax != nil && (*relation.TargetMax < 1 || *relation.TargetMax > 10000)) {
			return ProjectConfig{}, invalid("invalid_relation", "关系须填写正反向名称、两端类型及有效的数量限制")
		}
		if err := NormalizeRecordHierarchyRelation(relation); err != nil {
			return ProjectConfig{}, err
		}
		relationIDs[relation.ID] = *relation
		if relation.TargetFieldID == "" && relation.TargetOptionID == "" {
			continue
		}
		field, exists := indexBy(target.Fields, func(field Field) string { return field.ID })[relation.TargetFieldID]
		_, optionExists := indexBy(field.Options, func(option Option) string { return option.ID })[relation.TargetOptionID]
		if !exists || field.Kind != "select" || !optionExists {
			return ProjectConfig{}, invalid("invalid_relation_filter", "关系分类限制须使用目标类型的单选字段及选项")
		}
		if field.HasReadRestrictions() {
			return ProjectConfig{}, invalid("restricted_relation_field", "关系分类限制不能使用读取权限受限的字段")
		}
	}
	if err := ValidateProjectConfigSprintSettings(config, definition); err != nil {
		return ProjectConfig{}, err
	}
	if err := NormalizeTaskTemplates(config.TaskTemplates, typeIDs, relationIDs); err != nil {
		return ProjectConfig{}, err
	}
	return config, nil
}

func NormalizeRecordNumberSeries(series []RecordNumberSeries, projectTypes map[string]Type) ([]RecordNumberSeries, error) {
	if len(series) > 50 {
		return nil, invalid("invalid_record_number_series", "项目最多可设置 50 个工作项编号系列")
	}
	result := slices.Clone(series)
	ids, prefixes := make(map[string]bool, len(result)), make(map[string]bool, len(result))
	boundTypes := make(map[string]bool)
	for i := range result {
		entry := &result[i]
		if !configIdentifier.MatchString(entry.ID) || !recordNumberSeriesPrefix.MatchString(entry.Prefix) ||
			ids[entry.ID] || prefixes[entry.Prefix] {
			return nil, invalid("invalid_record_number_series", "编号系列的标识和大写字母数字前缀须有效且唯一")
		}
		ids[entry.ID], prefixes[entry.Prefix] = true, true
		if len(entry.TypeIDs) == 0 || len(entry.TypeIDs) > 80 {
			return nil, invalid("invalid_record_number_series", "每个编号系列须绑定 1 至 80 个工作项类型")
		}
		for _, typeID := range entry.TypeIDs {
			if !configIdentifier.MatchString(typeID) || boundTypes[typeID] ||
				(projectTypes != nil && projectTypes[typeID].ID == "") {
				return nil, invalid("invalid_record_number_series", "编号系列只能绑定可用类型，每种类型只能绑定一次")
			}
			boundTypes[typeID] = true
		}
		entry.TypeIDs = slices.Sorted(slices.Values(entry.TypeIDs))
	}
	slices.SortFunc(result, func(left, right RecordNumberSeries) int { return strings.Compare(left.ID, right.ID) })
	return result, nil
}

func normalizeProjectTypeAccess(kind *Type) error {
	if err := ValidateWorkItemActionPolicy(kind.ActionPolicy); err != nil {
		return err
	}
	var err error
	kind.Visibility, err = NormalizeRecordVisibility(kind.Visibility)
	if err != nil {
		return err
	}
	kind.ReadGroupIDs, err = NormalizePermissionGroupIDs(kind.ReadGroupIDs)
	if err != nil {
		return err
	}
	for i := range kind.Fields {
		field := &kind.Fields[i]
		field.ReadRoleIDs, field.WriteRoleIDs, err = NormalizeFieldAccessRoles(field.ReadRoleIDs, field.WriteRoleIDs)
		if err != nil {
			return err
		}
		field.ReadGroupIDs, field.WriteGroupIDs, err = NormalizeFieldAccessGroups(field.ReadGroupIDs, field.WriteGroupIDs)
		if err != nil {
			return err
		}
	}
	if len(kind.VisibilityRules) > 0 {
		return NormalizeWorkItemVisibilityRules(kind.VisibilityRules, indexBy(kind.Fields, func(field Field) string { return field.ID }))
	}
	return nil
}

func NormalizeFields(kind *Type) error {
	if kind.Fields == nil {
		kind.Fields = []Field{}
	}
	if len(kind.Fields) > 80 {
		return invalid("invalid_field", "每种工作项类型最多可设置 80 个字段")
	}
	fieldIDs := map[string]bool{}
	fieldKeys := map[string]bool{}
	for index := range kind.Fields {
		field := &kind.Fields[index]
		field.Name = strings.TrimSpace(field.Name)
		if !configIdentifier.MatchString(field.ID) || !configIdentifier.MatchString(field.Key) ||
			fieldIDs[field.ID] || fieldKeys[field.Key] || !configText(field.Name, 120) {
			return invalid("invalid_field", "字段的标识、键和名称无效或重复")
		}
		if err := normalizeFieldHelpText(&field.HelpText); err != nil {
			return err
		}
		helpLinks, err := NormalizeFieldHelpLinks(field.HelpLinks)
		if err != nil {
			return err
		}
		field.HelpLinks = helpLinks
		fieldIDs[field.ID], fieldKeys[field.Key] = true, true
		if err := normalizeFieldKindOptions(field.Kind, field.Options); err != nil {
			return err
		}
		if err := NormalizeCompoundField(field); err != nil {
			return err
		}
		if err := formulaexpr.NormalizeField(*field); err != nil {
			return err
		}
		if err := NormalizeFieldNumberFormat(field.Kind, field.Formula, &field.NumberFormat); err != nil {
			return err
		}
	}
	return nil
}

// NormalizeFieldNumberFormat validates display-only numberFormat and normalizes an
// empty object to nil so definitions without formatting keep identical JSON.
func NormalizeFieldNumberFormat(kind string, formula *FormulaDefinition, target **NumberFormat) error {
	if target == nil || *target == nil {
		return nil
	}
	allowed := kind == "number" || (kind == FormulaFieldKind && formula != nil && formula.ResultKind == "number")
	if !allowed {
		return invalid("invalid_field", "只有数字字段、数值型公式字段和复合字段的数字子字段可配置数字格式")
	}
	format := configmodel.CloneNumberFormat(*target)
	if format.Decimals != nil && (*format.Decimals < 0 || *format.Decimals > MaxNumberFormatDecimals) {
		return invalid("invalid_field", "数字格式小数位数须为 0 至 6")
	}
	switch format.Style {
	case "", "plain", "percent":
	default:
		return invalid("invalid_field", "数字格式样式须为 plain 或 percent")
	}
	format.Unit = strings.TrimSpace(format.Unit)
	if format.Unit != "" && !validate.StrictConfigText(format.Unit, MaxNumberFormatUnitRunes) {
		return invalid("invalid_field", "数字格式单位须为有效文本，最多 16 个字符")
	}
	if format.Decimals == nil && !format.Grouping && format.Style == "" && format.Unit == "" {
		*target = nil
		return nil
	}
	*target = format
	return nil
}

func normalizeFieldHelpText(helpText *string) error {
	*helpText = strings.TrimSpace(*helpText)
	if *helpText != "" && (!utf8.ValidString(*helpText) || !configText(*helpText, 500)) {
		return invalid("invalid_field_help_text", "字段填写说明须为有效文本，最多 500 个字符")
	}
	return nil
}

func NormalizeFieldHelpLinks(links []FieldHelpLink) ([]FieldHelpLink, error) {
	if len(links) == 0 {
		return nil, nil
	}
	invalidLinks := invalid("invalid_field_help_links", "字段填写说明最多包含 8 个不重复的链接，标签最多 100 字，地址须为不含凭据的 HTTP 或 HTTPS 链接且不超过 2048 字节")
	if len(links) > MaxFieldHelpLinks {
		return nil, invalidLinks
	}
	links = slices.Clone(links)
	seen := make(map[FieldHelpLink]bool, len(links))
	for i, link := range links {
		if !utf8.ValidString(link.Label) || !utf8.ValidString(link.URL) ||
			strings.ContainsFunc(link.Label, unicode.IsControl) || strings.ContainsFunc(link.URL, unicode.IsControl) {
			return nil, invalidLinks
		}
		link.Label = strings.TrimSpace(link.Label)
		link.URL = strings.TrimSpace(link.URL)
		if !configText(link.Label, 100) || len(link.URL) > 2048 || !validate.ValidFieldURL(link.URL) || seen[link] {
			return nil, invalidLinks
		}
		seen[link] = true
		links[i] = link
	}
	return links, nil
}

// namedColors are the colors of options and statuses.
var namedColors = []string{"gray", "red", "orange", "yellow", "green", "teal", "blue", "purple", "pink", "brown"}

func normalizeFieldKindOptions(kind string, options []Option) error {
	switch kind {
	case "text", "number", "boolean", "date", "date_range", "percentage", "url", "member", "multi_member", "rich_text", "tags", AttachmentFieldKind, CompoundFieldKind, FormulaFieldKind:
		if len(options) != 0 {
			return invalid("invalid_field_option", "只有单选和多选字段可配置选项")
		}
	case "select", "multi_select":
		if len(options) == 0 || len(options) > 100 {
			return invalid("invalid_field_option", "选择字段须配置 1 至 100 个选项")
		}
	default:
		return invalid("invalid_field_kind", "字段类型不受支持")
	}
	optionIDs := make(map[string]bool, len(options))
	parentByID := make(map[string]string, len(options))
	for i := range options {
		option := &options[i]
		option.Label = strings.TrimSpace(option.Label)
		if !configIdentifier.MatchString(option.ID) || optionIDs[option.ID] || !configText(option.Label, 120) {
			return invalid("invalid_field_option", "选项的标识和名称无效或重复")
		}
		if option.Color != "" && !slices.Contains(namedColors, option.Color) {
			return invalid("invalid_field_option", "选项颜色不受支持")
		}
		if option.ParentID != "" && (!configIdentifier.MatchString(option.ParentID) || option.ParentID == option.ID) {
			return invalid("invalid_field_option", "选项的上级须指向同一字段内的其他有效选项")
		}
		optionIDs[option.ID] = true
		if option.ParentID != "" {
			parentByID[option.ID] = option.ParentID
		}
	}
	for id, parentID := range parentByID {
		if !optionIDs[parentID] {
			return invalid("invalid_field_option", "选项的上级须指向同一字段内的其他有效选项")
		}
		visited := map[string]bool{id: true}
		depth := 1
		for cur := parentID; cur != ""; cur = parentByID[cur] {
			if visited[cur] {
				return invalid("invalid_field_option", "选项层级不能形成循环")
			}
			visited[cur] = true
			depth++
			if depth > MaxOptionDepth {
				return invalid("invalid_field_option", "选项层级最多 5 级")
			}
		}
	}
	return nil
}

func NormalizeWorkflow(workflow *Workflow) error {
	if err := NormalizeWorkflowShape(workflow); err != nil {
		return err
	}
	for _, status := range workflow.Statuses {
		if err := ValidateWorkflowStatusArchive(status, workflow.InitialStatusID, false); err != nil {
			return err
		}
	}
	return nil
}

func ValidateWorkflowStatusArchive(status WorkflowStatus, initialStatusID string, hasNodeFlow bool) error {
	if status.ArchiveOnEnter && (status.ID == initialStatusID || status.Category != "done" || hasNodeFlow) {
		return invalid("invalid_workflow_status_archive", "仅状态流程中非初始的已完成状态可设置进入时归档")
	}
	return nil
}

func NormalizeWorkflowShape(workflow *Workflow) error {
	if len(workflow.Statuses) == 0 || len(workflow.Statuses) > 50 || len(workflow.Transitions) > 500 {
		return invalid("invalid_workflow", "流程须设置 1 至 50 个状态，且最多有 500 条流转")
	}
	statusIDs := map[string]bool{}
	for index := range workflow.Statuses {
		status := &workflow.Statuses[index]
		status.Name = strings.TrimSpace(status.Name)
		if !configIdentifier.MatchString(status.ID) || statusIDs[status.ID] || !configText(status.Name, 120) ||
			(status.Category != "todo" && status.Category != "in_progress" && status.Category != "done") {
			return invalid("invalid_workflow_status", "状态标识、名称或状态分类无效")
		}
		if status.Color != "" && !slices.Contains(namedColors, status.Color) {
			return invalid("invalid_workflow_status", "状态颜色不受支持")
		}
		statusIDs[status.ID] = true
	}
	if !statusIDs[workflow.InitialStatusID] {
		return invalid("invalid_workflow_initial", "初始状态须指向流程中的有效状态")
	}
	transitions := map[WorkflowTransition]bool{}
	if workflow.Transitions == nil {
		workflow.Transitions = []WorkflowTransition{}
	}
	for _, transition := range workflow.Transitions {
		if !statusIDs[transition.From] || !statusIDs[transition.To] || transition.From == transition.To || transitions[transition] {
			return invalid("invalid_workflow_transition", "流转须连接不同的有效状态，同一方向不可重复")
		}
		transitions[transition] = true
	}
	return nil
}

func CloneCompoundChildren(children []CompoundFieldChild) []CompoundFieldChild {
	cloned := slices.Clone(children)
	for i := range cloned {
		cloned[i].Options = slices.Clone(cloned[i].Options)
		cloned[i].HelpLinks = slices.Clone(cloned[i].HelpLinks)
		cloned[i].NumberFormat = configmodel.CloneNumberFormat(cloned[i].NumberFormat)
	}
	return cloned
}

func CompoundChildrenHaveHelp(children []CompoundFieldChild) bool {
	return slices.ContainsFunc(children, func(child CompoundFieldChild) bool { return child.HelpText != "" || len(child.HelpLinks) != 0 })
}

func RedactCompoundChildHelp(children []CompoundFieldChild) []CompoundFieldChild {
	if !CompoundChildrenHaveHelp(children) {
		return children
	}
	children = slices.Clone(children)
	for i := range children {
		children[i].HelpText = ""
		children[i].HelpLinks = nil
	}
	return children
}

func NormalizeCompoundField(field *Field) error {
	if field.Kind != CompoundFieldKind {
		if len(field.Children) != 0 || field.CompoundLayout != "" {
			return invalid("invalid_compound_field", "只有复合字段可配置子字段和布局")
		}
		return nil
	}
	if field.CompoundLayout == "" {
		field.CompoundLayout = "list"
	}
	if field.CompoundLayout != "list" && field.CompoundLayout != "form" {
		return invalid("invalid_compound_field", "复合字段布局须为列表或表单")
	}
	if len(field.Children) == 0 || len(field.Children) > MaxCompoundChildren {
		return invalid("invalid_compound_field", "复合字段须配置 1 至 16 个子字段")
	}
	seen := make(map[string]bool, len(field.Children))
	for i := range field.Children {
		child := &field.Children[i]
		child.Name = strings.TrimSpace(child.Name)
		if !configIdentifier.MatchString(child.ID) || seen[child.ID] || !configText(child.Name, 120) {
			return invalid("invalid_compound_field", "复合字段的子字段标识和名称必须有效，且标识不能重复")
		}
		if err := normalizeFieldHelpText(&child.HelpText); err != nil {
			return err
		}
		helpLinks, err := NormalizeFieldHelpLinks(child.HelpLinks)
		if err != nil {
			return err
		}
		child.HelpLinks = helpLinks
		seen[child.ID] = true
		if child.Kind == CompoundFieldKind || child.Kind == AttachmentFieldKind || child.Kind == FormulaFieldKind {
			return invalid("invalid_compound_field", "复合字段的子字段暂不支持复合、附件或公式类型")
		}
		if err := normalizeFieldKindOptions(child.Kind, child.Options); err != nil {
			return err
		}
		if err := NormalizeFieldNumberFormat(child.Kind, nil, &child.NumberFormat); err != nil {
			return err
		}
	}
	return nil
}

func FieldValueReferencesMembers(field Field, value json.RawMessage) bool {
	if workitemmodel.IsMemberField(field.Kind) {
		return true
	}
	if field.Kind != CompoundFieldKind || !slices.ContainsFunc(field.Children, func(child CompoundFieldChild) bool { return workitemmodel.IsMemberField(child.Kind) }) {
		return false
	}
	rows, err := workitemmodel.ParseCompoundFieldRows(value)
	if err != nil {
		return false
	}
	for _, row := range rows {
		for _, child := range field.Children {
			if len(workitemmodel.MemberFieldValues(child.AsField(), row[child.ID])) != 0 {
				return true
			}
		}
	}
	return false
}
