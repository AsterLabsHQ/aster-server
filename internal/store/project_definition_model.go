package store

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type ProjectDefinition struct {
	Revision        int64                            `json:"revision"`
	Types           []ProjectWorkItemType            `json:"types"`
	Fields          []ProjectField                   `json:"fields"`
	Roles           []ProjectRoleDefinition          `json:"roles"`
	Relations       []Relation                       `json:"relations"`
	HierarchyTrees  []ProjectHierarchyTree           `json:"hierarchyTrees,omitempty"`
	Workflows       []ProjectWorkflow                `json:"workflows"`
	Forms           []ProjectForm                    `json:"forms"`
	Rollups         []ProjectRollup                  `json:"rollups,omitempty"`
	AggregateFields []ProjectAggregateField          `json:"aggregateFields,omitempty"`
	NodeResources   []ProjectNodeResource            `json:"nodeResources,omitempty"`
	TaskResources   []ProjectTaskResource            `json:"taskResources,omitempty"`
	ReviewElements  []ProjectReviewElementDefinition `json:"reviewElements,omitempty"`
}

type ProjectWorkItemType struct {
	ID                           string                             `json:"id"`
	Key                          string                             `json:"key"`
	Name                         string                             `json:"name"`
	IsTask                       bool                               `json:"isTask,omitempty"`
	Disabled                     bool                               `json:"disabled,omitempty"`
	WorkTimeTracking             string                             `json:"workTimeTracking,omitempty"`
	OverallSchedule              *WorkItemOverallSchedule           `json:"overallSchedule,omitempty"`
	Visibility                   string                             `json:"visibility,omitempty"`
	ReadGroupIDs                 []string                           `json:"readGroupIds,omitempty"`
	VisibilityRules              []WorkItemVisibilityRule           `json:"visibilityRules,omitempty"`
	ActionPolicy                 *WorkItemActionPolicy              `json:"actionPolicy,omitempty"`
	FieldBindings                []ProjectFieldBinding              `json:"fieldBindings"`
	RoleIDs                      []string                           `json:"roleIds"`
	WorkflowIDs                  []string                           `json:"workflowIds"`
	DefaultWorkflowID            string                             `json:"defaultWorkflowId,omitempty"`
	WorkflowSelectionRules       []WorkflowSelectionRule            `json:"workflowSelectionRules,omitempty"`
	RoleDefaultRules             []RoleDefaultRule                  `json:"roleDefaultRules,omitempty"`
	RoleDefaultBusinessLineModes map[string]string                  `json:"roleDefaultBusinessLineModes,omitempty"`
	RoleAppearancePolicies       map[string]RoleAppearancePolicy    `json:"roleAppearancePolicies,omitempty"`
	CrossSpaceFields             []ProjectCrossSpaceFieldDefinition `json:"crossSpaceFields,omitempty"`
	PlanDeliverables             *ProjectPlanDeliverables           `json:"planDeliverables,omitempty"`
	BusinessLineForm             *ProjectBusinessLineForm           `json:"businessLineForm,omitempty"`
	CreateFormID                 string                             `json:"createFormId,omitempty"`
	DetailFormID                 string                             `json:"detailFormId,omitempty"`
	DetailFormVariants           []ProjectDetailFormVariant         `json:"detailFormVariants,omitempty"`
	DetailMetricCharts           []ProjectDetailMetricChart         `json:"detailMetricCharts,omitempty"`
	Baseline                     *ProjectWorkItemBaselinePolicy     `json:"baseline,omitempty"`
}

type ProjectWorkItemBaselinePolicy struct {
	Enabled       bool     `json:"enabled"`
	EditorRoleIDs []string `json:"editorRoleIds,omitempty"`
}

type ProjectDetailFormVariant struct {
	FormID          string   `json:"formId"`
	RoleIDs         []string `json:"roleIds,omitempty"`
	BusinessLineKey string   `json:"businessLineKey,omitempty"`
}

type ProjectFieldBinding struct {
	FieldID       string          `json:"fieldId"`
	Required      bool            `json:"required,omitempty"`
	DefaultValue  json.RawMessage `json:"defaultValue,omitempty"`
	ReadRoleIDs   []string        `json:"readRoleIds,omitempty"`
	WriteRoleIDs  []string        `json:"writeRoleIds,omitempty"`
	ReadGroupIDs  []string        `json:"readGroupIds,omitempty"`
	WriteGroupIDs []string        `json:"writeGroupIds,omitempty"`
}

func (binding ProjectFieldBinding) hasReadRestrictions() bool {
	return len(binding.ReadRoleIDs) > 0 || len(binding.ReadGroupIDs) > 0
}

type ProjectField struct {
	ID             string               `json:"id"`
	Key            string               `json:"key"`
	Name           string               `json:"name"`
	HelpText       string               `json:"helpText,omitempty"`
	HelpLinks      []FieldHelpLink      `json:"helpLinks,omitempty"`
	Kind           string               `json:"kind"`
	Options        []Option             `json:"options,omitempty"`
	Children       []CompoundFieldChild `json:"children,omitempty"`
	CompoundLayout string               `json:"compoundLayout,omitempty"`
	Formula        *FormulaDefinition   `json:"formula,omitempty"`
}

type ProjectRoleDefinition struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Name     string `json:"name"`
	Multiple bool   `json:"multiple,omitempty"`
}

type ProjectWorkflow struct {
	ID              string                      `json:"id"`
	Key             string                      `json:"key"`
	Name            string                      `json:"name"`
	InitialStatusID string                      `json:"initialStatusId"`
	Statuses        []WorkflowStatus            `json:"statuses"`
	Transitions     []ProjectWorkflowTransition `json:"transitions"`
	NodeFlow        *ProjectNodeFlow            `json:"nodeFlow,omitempty"`
}

type ProjectWorkflowTransition struct {
	From    string   `json:"from"`
	To      string   `json:"to"`
	RoleIDs []string `json:"roleIds,omitempty"`
	FormID  string   `json:"formId,omitempty"`
}

type ProjectForm struct {
	ID              string               `json:"id"`
	Key             string               `json:"key"`
	Name            string               `json:"name"`
	TypeID          string               `json:"typeId"`
	Context         string               `json:"context"`
	Fields          []ProjectFormField   `json:"fields"`
	RequiredRoleIDs []string             `json:"requiredRoleIds,omitempty"`
	DetailLayout    *ProjectDetailLayout `json:"detailLayout,omitempty"`
}

type ProjectDetailLayout struct {
	Tabs []ProjectDetailLayoutTab `json:"tabs"`
}

type ProjectDetailLayoutTab struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Groups       []ProjectDetailLayoutGroup `json:"groups"`
	RelatedViews []ProjectDetailRelatedView `json:"relatedViews,omitempty"`
}

type ProjectDetailRelatedView struct {
	ID                string                           `json:"id"`
	Name              string                           `json:"name"`
	Mode              string                           `json:"mode,omitempty"`
	Tree              *ProjectTreeViewSettings         `json:"tree,omitempty"`
	NameTemplate      []ProjectRelatedViewNamePart     `json:"nameTemplate,omitempty"`
	Sources           []ProjectDetailRelatedViewSource `json:"sources,omitempty"`
	Columns           []ProjectRelatedViewColumn       `json:"columns,omitempty"`
	DefaultOperations *RecordRelatedViewOperations     `json:"defaultOperations,omitempty"`
	Collaborators     *ProjectRelatedViewCollaborators `json:"collaborators,omitempty"`
}

type ProjectRelatedViewNamePart struct {
	Text        string `json:"text,omitempty"`
	RecordTitle bool   `json:"recordTitle,omitempty"`
	FieldID     string `json:"fieldId,omitempty"`
}

type ProjectRelatedViewCollaborators struct {
	AnyMember bool     `json:"anyMember,omitempty"`
	Creator   bool     `json:"creator,omitempty"`
	RoleIDs   []string `json:"roleIds,omitempty"`
}

type ProjectDetailRelatedViewSource struct {
	ID                string                       `json:"id"`
	Name              string                       `json:"name"`
	TypeID            string                       `json:"typeId,omitempty"`
	RelationID        string                       `json:"relationId,omitempty"`
	Direction         string                       `json:"direction,omitempty"`
	CrossSpaceFieldID string                       `json:"crossSpaceFieldId,omitempty"`
	WorkflowIDs       []string                     `json:"workflowIds,omitempty"`
	Filter            *RecordQueryFilter           `json:"filter,omitempty"`
	CrossSpaceFilter  *CrossSpaceRelatedViewFilter `json:"crossSpaceFilter,omitempty"`
}

type ProjectRelatedViewColumn struct {
	Kind             string                            `json:"kind"`
	AggregateFieldID string                            `json:"aggregateFieldId,omitempty"`
	ID               string                            `json:"id,omitempty"`
	Name             string                            `json:"name,omitempty"`
	FieldKind        string                            `json:"fieldKind,omitempty"`
	Mappings         []ProjectRelatedViewColumnMapping `json:"mappings,omitempty"`
}

type ProjectRelatedViewColumnMapping struct {
	SourceID string `json:"sourceId"`
	FieldID  string `json:"fieldId,omitempty"`
	FieldKey string `json:"fieldKey,omitempty"`
}

type ProjectAggregateField struct {
	ID        string                         `json:"id"`
	Key       string                         `json:"key"`
	Name      string                         `json:"name"`
	FieldKind string                         `json:"fieldKind"`
	Mappings  []ProjectAggregateFieldMapping `json:"mappings"`
}

type ProjectAggregateFieldMapping struct {
	TypeID            string `json:"typeId,omitempty"`
	FieldID           string `json:"fieldId,omitempty"`
	AnchorTypeID      string `json:"anchorTypeId,omitempty"`
	CrossSpaceFieldID string `json:"crossSpaceFieldId,omitempty"`
	FieldKey          string `json:"fieldKey,omitempty"`
}

type ProjectDetailLayoutGroup struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	FieldIDs []string `json:"fieldIds"`
}

type ProjectFormField struct {
	FieldID      string                `json:"fieldId"`
	Required     bool                  `json:"required,omitempty"`
	RequiredWhen *ProjectFormCondition `json:"requiredWhen,omitempty"`
}

type ProjectFormCondition struct {
	FieldID string          `json:"fieldId"`
	Equals  json.RawMessage `json:"equals"`
}

func (field ProjectField) asProjectField(required bool) Field {
	return Field{ID: field.ID, Key: field.Key, Name: field.Name, HelpText: field.HelpText, HelpLinks: field.HelpLinks, Kind: field.Kind, Required: required, Options: field.Options,
		Children: field.Children, CompoundLayout: field.CompoundLayout, Formula: field.Formula}
}

func (binding ProjectFieldBinding) asProjectField(definition ProjectField) Field {
	field := definition.asProjectField(binding.Required)
	field.ReadRoleIDs, field.WriteRoleIDs = binding.ReadRoleIDs, binding.WriteRoleIDs
	field.ReadGroupIDs, field.WriteGroupIDs = binding.ReadGroupIDs, binding.WriteGroupIDs
	return field
}

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func (config *ProjectDefinition) initializeLists() {
	config.Types = sliceOrEmpty(config.Types)
	config.Fields = sliceOrEmpty(config.Fields)
	config.Roles = sliceOrEmpty(config.Roles)
	config.Relations = sliceOrEmpty(config.Relations)
	config.Workflows = sliceOrEmpty(config.Workflows)
	config.Forms = sliceOrEmpty(config.Forms)
}

func normalizeProjectDefinition(config *ProjectDefinition) error {
	config.initializeLists()
	if len(config.Types) > 80 || len(config.Fields) > 320 || len(config.Roles) > 160 ||
		len(config.Relations) > 150 || len(config.Workflows) > 160 || len(config.Forms) > 240 {
		return invalid("project_definition_limit", "项目定义项超出数量上限")
	}
	types, fields, roles := map[string]bool{}, map[string]bool{}, map[string]bool{}
	fieldDefinitions := indexBy(config.Fields, func(field ProjectField) string { return field.ID })
	roleDefinitions := indexBy(config.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	for i := range config.Types {
		kind := &config.Types[i]
		if !registerProjectDefinition(types, kind.ID, kind.Key, &kind.Name) {
			return invalid("invalid_project_type", "工作项类型的标识、键和名称无效或重复")
		}
		if err := normalizeProjectType(kind, fieldDefinitions); err != nil {
			return err
		}
		if err := validateProjectDefinitionOverallSchedule(*kind, fieldDefinitions, roleDefinitions); err != nil {
			return err
		}
		if kind.OverallSchedule != nil {
			kind.OverallSchedule = cloneWorkItemOverallSchedule(kind.OverallSchedule)
			slices.Sort(kind.OverallSchedule.RoleIDs)
		}
	}
	for i := range config.Fields {
		field := &config.Fields[i]
		if !registerProjectDefinition(fields, field.ID, field.Key, &field.Name) {
			return invalid("invalid_project_field", "字段的标识、键和名称无效或重复")
		}
		kind := Type{Fields: []Field{field.asProjectField(false)}}
		if err := normalizeFields(&kind); err != nil {
			return err
		}
		field.HelpText, field.HelpLinks = kind.Fields[0].HelpText, kind.Fields[0].HelpLinks
		field.Options = kind.Fields[0].Options
		field.Children, field.CompoundLayout = kind.Fields[0].Children, kind.Fields[0].CompoundLayout
	}
	for i := range config.Roles {
		role := &config.Roles[i]
		if !registerProjectDefinition(roles, role.ID, role.Key, &role.Name) {
			return invalid("invalid_project_role_definition", "流程角色的标识、键和名称无效或重复")
		}
	}
	if err := normalizeProjectNodeResources(config.NodeResources); err != nil {
		return err
	}
	if err := normalizeProjectTaskResources(config.TaskResources); err != nil {
		return err
	}
	if err := normalizeProjectReviewElements(config.ReviewElements); err != nil {
		return err
	}
	resolveProjectNodeResources(config)
	if err := normalizeProjectFlowAndRelations(config); err != nil {
		return err
	}
	if err := normalizeProjectAggregateFields(config.AggregateFields); err != nil {
		return err
	}
	if err := validateProjectAggregateReferences(config.Forms, projectAggregateFieldsByID(config.AggregateFields)); err != nil {
		return err
	}
	if err := normalizeProjectRollups(config.Rollups); err != nil {
		return err
	}
	return normalizeProjectHierarchyTrees(config.HierarchyTrees)
}

func registerProjectDefinition(seen map[string]bool, id, key string, name *string) bool {
	*name = strings.TrimSpace(*name)
	if !configIdentifier.MatchString(id) || !configIdentifier.MatchString(key) || !configText(*name, 120) ||
		seen["id:"+id] || seen["key:"+key] {
		return false
	}
	seen["id:"+id], seen["key:"+key] = true, true
	return true
}

func normalizeProjectType(kind *ProjectWorkItemType, fieldsByID map[string]ProjectField) error {
	if err := validateWorkTimeTracking(kind.WorkTimeTracking); err != nil {
		return err
	}
	var err error
	kind.Visibility, err = normalizeRecordVisibility(kind.Visibility)
	if err != nil {
		return err
	}
	if err := validateWorkItemActionPolicy(kind.ActionPolicy); err != nil {
		return err
	}
	kind.ReadGroupIDs, err = normalizePermissionGroupIDs(kind.ReadGroupIDs)
	if err != nil {
		return err
	}
	kind.FieldBindings = sliceOrEmpty(kind.FieldBindings)
	kind.RoleIDs = sliceOrEmpty(kind.RoleIDs)
	kind.WorkflowIDs = sliceOrEmpty(kind.WorkflowIDs)
	if !validDefinitionIDs(kind.RoleIDs, 80) || !validDefinitionIDs(kind.WorkflowIDs, 80) ||
		(kind.DefaultWorkflowID != "" && !configIdentifier.MatchString(kind.DefaultWorkflowID)) || len(kind.FieldBindings) > 80 {
		return invalid("invalid_project_type", "类型的字段、角色或流程绑定无效或超出上限")
	}
	fields := make([]string, 0, len(kind.FieldBindings))
	for i := range kind.FieldBindings {
		binding := &kind.FieldBindings[i]
		fields = append(fields, binding.FieldID)
		if fieldsByID[binding.FieldID].Kind == formulaFieldKind && (binding.Required || binding.DefaultValue != nil ||
			len(binding.WriteRoleIDs) > 0 || len(binding.WriteGroupIDs) > 0) {
			return readOnlyFormula()
		}
		binding.ReadRoleIDs, binding.WriteRoleIDs, err = normalizeFieldAccessRoles(binding.ReadRoleIDs, binding.WriteRoleIDs)
		if err != nil {
			return err
		}
		binding.ReadGroupIDs, binding.WriteGroupIDs, err = normalizeFieldAccessGroups(binding.ReadGroupIDs, binding.WriteGroupIDs)
		if err != nil {
			return err
		}
		value, err := normalizeProjectBindingDefault(binding.DefaultValue, fieldsByID[binding.FieldID])
		if err != nil {
			return err
		}
		binding.DefaultValue = value
	}
	if !validDefinitionIDs(fields, 80) {
		return invalid("invalid_project_type", "类型字段绑定的标识无效或重复")
	}
	if err := normalizeWorkItemVisibilityRules(kind.VisibilityRules, nil); err != nil {
		return err
	}
	if err := normalizeWorkflowSelectionRules(kind.WorkflowSelectionRules); err != nil {
		return err
	}
	if err := normalizeRoleDefaultRules(kind.RoleDefaultRules); err != nil {
		return err
	}
	if err := validateRoleDefaultBusinessLineModes(kind.RoleDefaultBusinessLineModes); err != nil {
		return err
	}
	if err := normalizeRoleAppearancePolicies(kind.RoleAppearancePolicies); err != nil {
		return err
	}
	if err := normalizeProjectCrossSpaceFields(kind.CrossSpaceFields); err != nil {
		return err
	}
	if err := normalizeProjectPlanDeliverables(&kind.PlanDeliverables); err != nil {
		return err
	}
	if kind.PlanDeliverables != nil && slices.ContainsFunc(kind.PlanDeliverables.Generate, func(entry ProjectPlanDeliverableGeneration) bool {
		return entry.ElementKey != ""
	}) {
		return invalid("invalid_review_element_reference", "只有流程节点或节点资源可以引用共享评审要素")
	}
	if err := normalizeProjectBusinessLineForm(kind.BusinessLineForm); err != nil {
		return err
	}
	kind.DetailMetricCharts, err = normalizeProjectDetailMetricCharts(kind.DetailMetricCharts)
	if err != nil {
		return err
	}
	if kind.Baseline != nil {
		policy := *kind.Baseline
		if len(policy.EditorRoleIDs) > 0 {
			if !validDefinitionIDs(policy.EditorRoleIDs, 80) {
				return invalid("invalid_baseline_policy", "基线编辑授权角色标识无效或重复")
			}
			policy.EditorRoleIDs = slices.Clone(policy.EditorRoleIDs)
			slices.Sort(policy.EditorRoleIDs)
		} else {
			policy.EditorRoleIDs = nil
		}
		kind.Baseline = &policy
	}
	return normalizeProjectTypeFormSelection(kind)
}

func normalizeProjectBindingDefault(raw json.RawMessage, definition ProjectField) (json.RawMessage, error) {
	fieldKind := definition.Kind
	if raw != nil && fieldKind == attachmentFieldKind {
		return nil, invalid("invalid_project_field_default", "附件字段不能在项目配置中预填附件")
	}
	if raw != nil && (fieldKind == "rich_text" || fieldKind == "tags") {
		if _, err := validateFieldValue(Field{Kind: fieldKind}, raw); err != nil {
			return nil, invalid("invalid_project_field_default", err.Error())
		}
		return bytes.Clone(bytes.TrimSpace(raw)), nil
	}
	value := bytes.TrimSpace(raw)
	if raw != nil && fieldKind == compoundFieldKind {
		if len(value) > 1<<16 || !validFieldJSON(value) || len(value) == 0 || value[0] != '[' {
			return nil, invalid("invalid_project_field_default", "复合默认值须为有效的行数组，最多 65536 字节")
		}
		return bytes.Clone(value), nil
	}
	if len(value) > 0 && (value[0] == '[' || value[0] == '{') {
		badDefault := invalid("invalid_project_field_default", "复合默认值须为选项标识数组或有效日期范围")
		if len(value) > 1<<16 || !json.Valid(value) {
			return nil, badDefault
		}
		if value[0] == '[' {
			ids, err := parseFieldIDList(value)
			if err != nil {
				return nil, badDefault
			}
			return json.Marshal(ids)
		}
		rangeValue, err := parseFieldDateRange(value)
		if err != nil {
			return nil, badDefault
		}
		return json.Marshal(rangeValue)
	}
	return normalizeProjectDefault(raw)
}

func normalizeProjectDefault(raw json.RawMessage) (json.RawMessage, error) {
	if raw == nil {
		return nil, nil
	}
	invalidDefault := invalid("invalid_project_field_default", "字段默认值须为有效的文本、数字或开关")
	value := bytes.TrimSpace(raw)
	if len(value) == 0 || len(value) > 1<<16 || !utf8.Valid(value) || !json.Valid(value) || !validFieldJSONEscapes(value) {
		return nil, invalidDefault
	}
	switch value[0] {
	case '"':
		var text string
		if err := json.Unmarshal(value, &text); err != nil || strings.ContainsRune(text, 0) {
			return nil, invalidDefault
		}
		return json.Marshal(text)
	case 't', 'f':
		return value, nil
	case '[', '{', 'n':
		return nil, invalidDefault
	}
	if len(value) > 1024 {
		return nil, invalidDefault
	}
	// Bound numeric expansion when PostgreSQL stores compact exponent notation as JSONB.
	if index := bytes.IndexAny(value, "eE"); index >= 0 {
		exponent, err := strconv.Atoi(string(value[index+1:]))
		if err != nil || exponent < -1024 || exponent > 1024 {
			return nil, invalidDefault
		}
	}
	if _, err := validateFieldValue(Field{Kind: "number"}, value); err != nil {
		return nil, invalidDefault
	}
	return value, nil
}

func validDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func normalizeProjectFlowAndRelations(config *ProjectDefinition) error {
	relations, workflows, forms := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i := range config.Relations {
		relation := &config.Relations[i]
		relation.Name, relation.ReverseName = strings.TrimSpace(relation.Name), strings.TrimSpace(relation.ReverseName)
		if !configIdentifier.MatchString(relation.ID) || relations[relation.ID] ||
			!configIdentifier.MatchString(relation.SourceTypeID) || !configIdentifier.MatchString(relation.TargetTypeID) ||
			!configText(relation.Name, 120) || !configText(relation.ReverseName, 120) ||
			(relation.SourceMax != nil && (*relation.SourceMax < 1 || *relation.SourceMax > 10000)) ||
			(relation.TargetMax != nil && (*relation.TargetMax < 1 || *relation.TargetMax > 10000)) ||
			(relation.TargetFieldID != "" && !configIdentifier.MatchString(relation.TargetFieldID)) ||
			(relation.TargetOptionID != "" && !configIdentifier.MatchString(relation.TargetOptionID)) {
			return invalid("invalid_project_relation", "关系的标识、名称、两端类型、分类条件或数量限制无效")
		}
		if err := normalizeRecordHierarchyRelation(relation); err != nil {
			return err
		}
		relations[relation.ID] = true
	}
	for i := range config.Workflows {
		workflow := &config.Workflows[i]
		if !registerProjectDefinition(workflows, workflow.ID, workflow.Key, &workflow.Name) {
			return invalid("invalid_project_workflow", "流程的标识、键和名称无效或重复")
		}
		if err := normalizeProjectWorkflowDraft(workflow); err != nil {
			return err
		}
	}
	for i := range config.Forms {
		form := &config.Forms[i]
		form.Fields = sliceOrEmpty(form.Fields)
		if !registerProjectDefinition(forms, form.ID, form.Key, &form.Name) || !configIdentifier.MatchString(form.TypeID) ||
			(form.Context != "create" && form.Context != "detail" && form.Context != "transition") || len(form.Fields) > 80 {
			return invalid("invalid_project_form", "表单的标识、名称、类型或用途无效，或字段数量超出上限")
		}
		fields := make([]string, 0, len(form.Fields))
		for _, item := range form.Fields {
			fields = append(fields, item.FieldID)
		}
		if !validDefinitionIDs(fields, 80) {
			return invalid("invalid_project_form", "表单字段的标识无效或重复")
		}
		if err := normalizeProjectFormOptions(form); err != nil {
			return err
		}
	}
	return nil
}

func normalizeProjectWorkflowDraft(workflow *ProjectWorkflow) error {
	workflow.Statuses = sliceOrEmpty(workflow.Statuses)
	workflow.Transitions = sliceOrEmpty(workflow.Transitions)
	if len(workflow.Statuses) > 50 || len(workflow.Transitions) > 500 ||
		(workflow.InitialStatusID != "" && !configIdentifier.MatchString(workflow.InitialStatusID)) {
		return invalid("invalid_project_workflow", "流程的初始状态、状态数量或流转数量无效")
	}
	for i := range workflow.Statuses {
		status := &workflow.Statuses[i]
		status.Name = strings.TrimSpace(status.Name)
		if !configIdentifier.MatchString(status.ID) || !configText(status.Name, 120) ||
			(status.Category != "todo" && status.Category != "in_progress" && status.Category != "done") {
			return invalid("invalid_workflow_status", "状态标识、名称或状态分类无效")
		}
	}
	for _, edge := range workflow.Transitions {
		if !configIdentifier.MatchString(edge.From) || !configIdentifier.MatchString(edge.To) || !validDefinitionIDs(edge.RoleIDs, 80) ||
			(edge.FormID != "" && !configIdentifier.MatchString(edge.FormID)) {
			return invalid("invalid_workflow_transition", "状态、角色或流转表单标识无效")
		}
	}
	if workflow.NodeFlow != nil {
		return normalizeProjectNodeFlowDraft(workflow.NodeFlow)
	}
	return nil
}
