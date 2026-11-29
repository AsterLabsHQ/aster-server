package store

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type ProjectConfig struct {
	Revision             int64                            `json:"revision"`
	SpaceReleaseRevision int64                            `json:"spaceReleaseRevision,omitempty"`
	Types                []Type                           `json:"types"`
	Modules              []Module                         `json:"modules"`
	Relations            []Relation                       `json:"relations"`
	TaskTemplates        []TaskTemplate                   `json:"taskTemplates,omitempty"`
	AutomationTemplates  []AutomationTemplate             `json:"automationTemplates,omitempty"`
	RecordNumberSeries   []RecordNumberSeries             `json:"recordNumberSeries,omitzero"`
	DefinitionSource     *ProjectTemplateDefinitionSource `json:"definitionSource,omitempty"`
	// The HTTP editor supplies a non-nil map keyed by the request's type index.
	TypeAvailabilitySpecified map[int]bool `json:"-"`
}

type RecordNumberSeries struct {
	ID      string   `json:"id"`
	Prefix  string   `json:"prefix"`
	TypeIDs []string `json:"typeIds"`
}

type ProjectTemplateDefinitionSource struct {
	Kind             string `json:"kind"`
	TemplateID       string `json:"templateId,omitempty"`
	TemplateRevision int64  `json:"templateRevision,omitempty"`
	ProjectID        string `json:"projectId,omitempty"`
	ProjectRevision  int64  `json:"projectRevision,omitempty"`
}

func templateDefinitionSource(templateID string, revision int64) *ProjectTemplateDefinitionSource {
	if templateID == "" {
		return nil
	}
	return &ProjectTemplateDefinitionSource{Kind: "project_template", TemplateID: templateID, TemplateRevision: revision}
}

func projectDefinitionSource(projectID string, revision int64) *ProjectTemplateDefinitionSource {
	if revision == 0 {
		return nil
	}
	return &ProjectTemplateDefinitionSource{Kind: "project", ProjectID: projectID, ProjectRevision: revision}
}

func (config ProjectConfig) managedDefinitions() bool {
	return config.SpaceReleaseRevision > 0 || config.DefinitionSource != nil
}

type Workflow struct {
	InitialStatusID string               `json:"initialStatusId"`
	Statuses        []WorkflowStatus     `json:"statuses"`
	Transitions     []WorkflowTransition `json:"transitions"`
}

type WorkflowStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Category       string `json:"category"`
	ArchiveOnEnter bool   `json:"archiveOnEnter,omitempty"`
}

type WorkflowTransition struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func statusArchivesOnEnter(workflow *Workflow, statusID string) bool {
	if workflow == nil || statusID == workflow.InitialStatusID {
		return false
	}
	return slices.ContainsFunc(workflow.Statuses, func(status WorkflowStatus) bool {
		return status.ID == statusID && status.Category == "done" && status.ArchiveOnEnter
	})
}

type Template struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	Description            string `json:"description,omitempty"`
	SpaceID                string `json:"spaceId,omitempty"`
	SpaceReleaseRevision   int64  `json:"spaceReleaseRevision,omitempty"`
	Revision               int64  `json:"revision,omitempty"`
	LifecycleRevision      int64  `json:"lifecycleRevision,omitempty"`
	SampleDataAvailable    bool   `json:"sampleDataAvailable,omitempty"`
	IndependentDefinitions bool   `json:"independentDefinitions,omitempty"`
}

type CreateTemplateInput struct {
	ProjectID              string `json:"projectId,omitempty"`
	CapturePreviewHash     string `json:"capturePreviewHash,omitempty"`
	SpaceID                string `json:"spaceId,omitempty"`
	SpaceReleaseRevision   int64  `json:"spaceReleaseRevision,omitempty"`
	SourceTemplateID       string `json:"sourceTemplateId,omitempty"`
	SourceTemplateRevision int64  `json:"sourceTemplateRevision,omitempty"`
	Name                   string `json:"name"`
	Description            string `json:"description,omitempty"`
	DraftOnly              bool   `json:"draftOnly,omitempty"`
	IndependentDefinitions bool   `json:"independentDefinitions,omitempty"`
}

type CreateProjectInput struct {
	Name                         string                               `json:"name"`
	TemplateID                   string                               `json:"templateId,omitempty"`
	TemplateRevision             int64                                `json:"templateRevision,omitempty"`
	TemplateParts                *[]string                            `json:"templateParts,omitempty"`
	SpaceID                      string                               `json:"spaceId,omitempty"`
	SpaceReleaseRevision         int64                                `json:"spaceReleaseRevision,omitempty"`
	GroupMappings                map[string]string                    `json:"groupMappings,omitempty"`
	CrossProjectDateRuleBindings []ProjectCrossProjectDateRuleBinding `json:"crossProjectDateRuleBindings,omitempty"`
	IncludeSampleData            bool                                 `json:"includeSampleData,omitempty"`
	PreviewHash                  string                               `json:"previewHash,omitempty"`
	IdempotencyKey               string                               `json:"-"`
}

func defaultWorkflow() *Workflow {
	return &Workflow{
		InitialStatusID: "todo",
		Statuses: []WorkflowStatus{
			{ID: "todo", Name: "待开始", Category: "todo"},
			{ID: "in_progress", Name: "进行中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []WorkflowTransition{
			{"todo", "in_progress"},
			{"in_progress", "todo"},
			{"in_progress", "done"},
			{"done", "in_progress"},
		},
	}
}

func decodeWorkflow(raw []byte) (*Workflow, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return defaultWorkflow(), nil
	}
	var result Workflow
	return &result, json.Unmarshal(raw, &result)
}

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
var recordNumberSeriesPrefix = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,11}$`)

const participantsRecordVisibility = "participants"

func normalizeRecordVisibility(visibility string) (string, error) {
	switch visibility {
	case "", "project":
		return "", nil
	case participantsRecordVisibility:
		return visibility, nil
	default:
		return "", invalid("invalid_record_visibility", "工作项可见性须为项目内可见或仅参与人员可见")
	}
}

func normalizeFieldAccessRoles(read, write []string) ([]string, []string, error) {
	if !validSpaceIDs(read, 80) || !validSpaceIDs(write, 80) {
		return nil, nil, invalid("invalid_field_access_roles", "字段读写角色无效、重复或超出上限")
	}
	return slices.Sorted(slices.Values(read)), slices.Sorted(slices.Values(write)), nil
}

func configText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func normalizeConfig(config ProjectConfig) (ProjectConfig, error) {
	return normalizeConfigWithDefinitions(config, config.managedDefinitions())
}

func normalizeConfigWithDefinitions(config ProjectConfig, managed bool) (ProjectConfig, error) {
	return normalizeConfigWithCatalog(config, managed, nil)
}

func normalizeConfigWithCatalog(config ProjectConfig, managed bool, definition *SpaceConfiguration) (ProjectConfig, error) {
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
	var rollups map[string]SpaceRollup
	if managed && definition != nil {
		rollups = indexBy(definition.Rollups, func(rollup SpaceRollup) string { return rollup.ID })
	}
	for index := range config.Types {
		kind := &config.Types[index]
		kind.Name = strings.TrimSpace(kind.Name)
		if _, exists := typeIDs[kind.ID]; exists || typeKeys[kind.Key] ||
			!configIdentifier.MatchString(kind.ID) || !configIdentifier.MatchString(kind.Key) || !configText(kind.Name, 120) {
			return ProjectConfig{}, invalid("invalid_type", "工作项类型的标识、键和名称无效或重复")
		}
		if err := validateWorkTimeTracking(kind.WorkTimeTracking); err != nil {
			return ProjectConfig{}, err
		}
		if err := normalizeFields(kind); err != nil {
			return ProjectConfig{}, err
		}
		if !managed && kind.OverallSchedule != nil {
			return ProjectConfig{}, invalid("invalid_work_item_overall_schedule", "请通过工作项类型定义配置整体排期")
		}
		if err := validateProjectOverallSchedule(*kind, definition); err != nil {
			return ProjectConfig{}, err
		}
		var formulaErr error
		validateFormulaFieldsWithRollups(kind.Fields, rollups, kind.ID, func(_ Field, err error) bool { formulaErr = err; return true })
		if formulaErr != nil {
			return ProjectConfig{}, formulaErr
		}
		if err := normalizeProjectTypeAccess(kind); err != nil {
			return ProjectConfig{}, err
		}
		if !managed && kind.ActionPolicy != nil {
			return ProjectConfig{}, invalid("invalid_work_item_action_policy", "仅空间发布版本可设置工作项操作权限")
		}
		if !managed && !projectTypeAccessIsOpen(*kind) {
			return ProjectConfig{}, invalid("record_access_requires_space_release", "仅空间发布版本可设置工作项可见性和字段读写权限")
		}
		if kind.Workflow == nil {
			kind.Workflow = defaultWorkflow()
		}
		if err := normalizeWorkflow(kind.Workflow); err != nil {
			return ProjectConfig{}, err
		}
		typeIDs[kind.ID] = *kind
		typeKeys[kind.Key] = true
	}
	if err := normalizeModules(config.Modules, typeIDs); err != nil {
		return ProjectConfig{}, err
	}
	var err error
	config.RecordNumberSeries, err = normalizeRecordNumberSeries(config.RecordNumberSeries, typeIDs)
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
		relationIDs[relation.ID] = *relation
		if relation.TargetFieldID == "" && relation.TargetOptionID == "" {
			continue
		}
		field, exists := indexBy(target.Fields, func(field Field) string { return field.ID })[relation.TargetFieldID]
		_, optionExists := indexBy(field.Options, func(option Option) string { return option.ID })[relation.TargetOptionID]
		if !exists || field.Kind != "select" || !optionExists {
			return ProjectConfig{}, invalid("invalid_relation_filter", "关系分类限制须使用目标类型的单选字段及选项")
		}
		if field.hasReadRestrictions() {
			return ProjectConfig{}, invalid("restricted_relation_field", "关系分类限制不能使用读取权限受限的字段")
		}
	}
	if err := normalizeTaskTemplates(config.TaskTemplates, typeIDs, relationIDs, !managed); err != nil {
		return ProjectConfig{}, err
	}
	return config, nil
}

func projectConfigUsesFormulaRollups(config ProjectConfig) bool {
	for _, kind := range config.Types {
		for _, field := range kind.Fields {
			if field.Formula != nil && !walkFormulaRollups(field.Formula.Expression, func(formulaRollupRef) bool { return false }) {
				return true
			}
		}
	}
	return false
}

func normalizeRecordNumberSeries(series []RecordNumberSeries, projectTypes map[string]Type) ([]RecordNumberSeries, error) {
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
	if err := validateWorkItemActionPolicy(kind.ActionPolicy); err != nil {
		return err
	}
	var err error
	kind.Visibility, err = normalizeRecordVisibility(kind.Visibility)
	if err != nil {
		return err
	}
	kind.ReadGroupIDs, err = normalizePermissionGroupIDs(kind.ReadGroupIDs)
	if err != nil {
		return err
	}
	for i := range kind.Fields {
		field := &kind.Fields[i]
		field.ReadRoleIDs, field.WriteRoleIDs, err = normalizeFieldAccessRoles(field.ReadRoleIDs, field.WriteRoleIDs)
		if err != nil {
			return err
		}
		field.ReadGroupIDs, field.WriteGroupIDs, err = normalizeFieldAccessGroups(field.ReadGroupIDs, field.WriteGroupIDs)
		if err != nil {
			return err
		}
	}
	if len(kind.VisibilityRules) > 0 {
		return normalizeWorkItemVisibilityRules(kind.VisibilityRules, indexBy(kind.Fields, func(field Field) string { return field.ID }))
	}
	return nil
}

func projectTypeAccessIsOpen(kind Type) bool {
	return kind.Visibility == "" && len(kind.ReadGroupIDs) == 0 && len(kind.VisibilityRules) == 0 && !slices.ContainsFunc(kind.Fields, func(field Field) bool {
		return field.hasReadRestrictions() || field.hasWriteRestrictions()
	})
}

func normalizeFields(kind *Type) error {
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
		helpLinks, err := normalizeFieldHelpLinks(field.HelpLinks)
		if err != nil {
			return err
		}
		field.HelpLinks = helpLinks
		fieldIDs[field.ID], fieldKeys[field.Key] = true, true
		if err := normalizeFieldKindOptions(field.Kind, field.Options); err != nil {
			return err
		}
		if err := normalizeCompoundField(field); err != nil {
			return err
		}
		if err := normalizeFieldFormula(*field); err != nil {
			return err
		}
	}
	return nil
}

func normalizeFieldHelpText(helpText *string) error {
	*helpText = strings.TrimSpace(*helpText)
	if *helpText != "" && (!utf8.ValidString(*helpText) || !configText(*helpText, 500)) {
		return invalid("invalid_field_help_text", "字段填写说明须为有效文本，最多 500 个字符")
	}
	return nil
}

func normalizeFieldKindOptions(kind string, options []Option) error {
	switch kind {
	case "text", "number", "boolean", "date", "date_range", "percentage", "url", "member", "multi_member", "rich_text", "tags", attachmentFieldKind, compoundFieldKind, formulaFieldKind:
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
	for i := range options {
		option := &options[i]
		option.Label = strings.TrimSpace(option.Label)
		if !configIdentifier.MatchString(option.ID) || optionIDs[option.ID] || !configText(option.Label, 120) {
			return invalid("invalid_field_option", "选项的标识和名称无效或重复")
		}
		optionIDs[option.ID] = true
	}
	return nil
}

func normalizeWorkflow(workflow *Workflow) error {
	if err := normalizeWorkflowShape(workflow); err != nil {
		return err
	}
	for _, status := range workflow.Statuses {
		if err := validateWorkflowStatusArchive(status, workflow.InitialStatusID, false); err != nil {
			return err
		}
	}
	return nil
}

func validateWorkflowStatusArchive(status WorkflowStatus, initialStatusID string, hasNodeFlow bool) error {
	if status.ArchiveOnEnter && (status.ID == initialStatusID || status.Category != "done" || hasNodeFlow) {
		return invalid("invalid_workflow_status_archive", "仅状态流程中非初始的已完成状态可设置进入时归档")
	}
	return nil
}

func normalizeWorkflowShape(workflow *Workflow) error {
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

func indexBy[T any](items []T, id func(T) string) map[string]T {
	result := make(map[string]T, len(items))
	for _, item := range items {
		result[id(item)] = item
	}
	return result
}
