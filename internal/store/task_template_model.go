package store

import (
	"encoding/json"
	"slices"
	"strings"
)

type TaskTemplate struct {
	ID               string                       `json:"id"`
	Name             string                       `json:"name"`
	ParentTypeID     string                       `json:"parentTypeId"`
	ParentWorkflowID string                       `json:"parentWorkflowId,omitempty"`
	Items            []TaskTemplateItem           `json:"items"`
	NodeDependencies []TaskTemplateNodeDependency `json:"nodeDependencies,omitempty"`
	ScheduleRules    []TaskTemplateScheduleRule   `json:"scheduleRules,omitempty"`
	DefaultOnCreate  bool                         `json:"defaultOnCreate,omitempty"`
	CreateCondition  *TaskTemplateCreateCondition `json:"createCondition,omitempty"`
}

type TaskTemplateNodeDependency struct {
	TaskItemID     string `json:"taskItemId"`
	NodeID         string `json:"nodeId"`
	Direction      string `json:"direction"`
	Kind           string `json:"kind"`
	ScheduleLinked *bool  `json:"scheduleLinked,omitempty"`
}

func normalizeTaskTemplateNodeDependencies(dependencies []TaskTemplateNodeDependency) []TaskTemplateNodeDependency {
	cloned := slices.Clone(dependencies)
	for i := range cloned {
		cloned[i].ScheduleLinked = normalizePresetScheduleLink(cloned[i].ScheduleLinked)
	}
	return cloned
}

const (
	taskTemplateNodeBeforeTask = "node_before_task"
	taskTemplateTaskBeforeNode = "task_before_node"
)

type TaskTemplateCreateCondition struct {
	FieldID  string `json:"fieldId"`
	OptionID string `json:"optionId"`
	Priority int    `json:"priority"`
}

type TaskTemplateItem struct {
	ID                             string                     `json:"id"`
	Title                          string                     `json:"title"`
	ResourceID                     string                     `json:"resourceId,omitempty"`
	TypeID                         string                     `json:"typeId"`
	OwnerNodeID                    string                     `json:"ownerNodeId,omitempty"`
	Values                         map[string]json.RawMessage `json:"values,omitempty"`
	EstimateMinutes                *int                       `json:"estimateMinutes,omitempty"`
	DurationWorkdays               *int                       `json:"durationWorkdays,omitempty"`
	DependsOn                      []string                   `json:"dependsOn,omitempty"`
	ScheduleExcludedPredecessorIDs []string                   `json:"scheduleExcludedPredecessorIds,omitempty"`
	InputFieldIDs                  []string                   `json:"inputFieldIds,omitempty"`
	AssigneeRoleID                 string                     `json:"assigneeRoleId,omitempty"`
	WorkflowID                     string                     `json:"workflowId,omitempty"`
	InitialLinks                   []TaskTemplateInitialLink  `json:"initialLinks,omitempty"`
}

func (item TaskTemplateItem) scheduleLinksPredecessor(id string) bool {
	return !slices.Contains(item.ScheduleExcludedPredecessorIDs, id)
}

func normalizeTaskTemplateScheduleExclusions(item *TaskTemplateItem) error {
	if len(item.ScheduleExcludedPredecessorIDs) == 0 {
		item.ScheduleExcludedPredecessorIDs = nil
		return nil
	}
	if len(item.ScheduleExcludedPredecessorIDs) >= maxTaskTemplateItems ||
		len(item.ScheduleExcludedPredecessorIDs) > len(item.DependsOn) {
		return invalidTaskTemplateScheduleExclusions()
	}
	exclusions := slices.Clone(item.ScheduleExcludedPredecessorIDs)
	slices.Sort(exclusions)
	for i, id := range exclusions {
		if !configIdentifier.MatchString(id) || !slices.Contains(item.DependsOn, id) ||
			(i > 0 && exclusions[i-1] == id) {
			return invalidTaskTemplateScheduleExclusions()
		}
	}
	item.ScheduleExcludedPredecessorIDs = exclusions
	return nil
}

func invalidTaskTemplateScheduleExclusions() error {
	return invalid("invalid_task_template_dependency", "不参与排期的前置项须来自当前工序的前置任务，且不得重复")
}

type TaskTemplateInitialLink struct {
	RelationID   string `json:"relationId"`
	Direction    string `json:"direction"`
	TargetItemID string `json:"targetItemId,omitempty"`
}

type TaskTemplateCatalog struct {
	Items                  []TaskTemplate `json:"items"`
	ConfigRevision         int64          `json:"configRevision"`
	UnavailableTemplateIDs []string       `json:"unavailableTemplateIds,omitempty"`
}

type ApplyTaskTemplateInput struct {
	AnchorDate                            string                                 `json:"anchorDate,omitempty"`
	ScheduleDirection                     string                                 `json:"scheduleDirection,omitempty"`
	ExpectedCalendarRevision              *int64                                 `json:"expectedCalendarRevision,omitempty"`
	AssigneeIDs                           []string                               `json:"assigneeIds,omitempty"`
	ExpectedConfigRevision                *int64                                 `json:"expectedConfigRevision,omitempty"`
	ExpectedRoleDefaultsRevision          *int64                                 `json:"expectedRoleDefaultsRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision *int64                                 `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	ItemAssignments                       map[string]TaskTemplateItemAssignments `json:"itemAssignments,omitempty"`
	ItemValues                            map[string]map[string]json.RawMessage  `json:"itemValues,omitempty"`
}

type CreateRecordTaskTemplateInput struct {
	ID                                    string                                 `json:"id,omitempty"`
	ExpectedTemplateID                    *string                                `json:"expectedTemplateId,omitempty"`
	Skip                                  bool                                   `json:"skip,omitempty"`
	AnchorDate                            string                                 `json:"anchorDate,omitempty"`
	ScheduleDirection                     string                                 `json:"scheduleDirection,omitempty"`
	ExpectedCalendarRevision              *int64                                 `json:"expectedCalendarRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision *int64                                 `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	AssigneeIDs                           []string                               `json:"assigneeIds,omitempty"`
	ItemAssignments                       map[string]TaskTemplateItemAssignments `json:"itemAssignments,omitempty"`
	ItemValues                            map[string]map[string]json.RawMessage  `json:"itemValues,omitempty"`
}

type CreatedTaskTemplateApplication struct {
	TemplateID string   `json:"templateId"`
	TaskIDs    []string `json:"taskIds"`
}

type TaskTemplateItemAssignments struct {
	AssigneeIDs     *[]string           `json:"assigneeIds,omitempty"`
	RoleAssignments map[string][]string `json:"roleAssignments,omitempty"`
}

type ApplyTaskTemplateResult struct {
	Items            []Record `json:"items"`
	CalendarRevision *int64   `json:"calendarRevision,omitempty"`
}

const (
	maxTaskTemplates     = 40
	maxTaskTemplateItems = 50
)

type taskTemplateCreateRuleKey struct {
	parentTypeID     string
	parentWorkflowID string
	fieldID          string
	optionID         string
	priority         int
}

func normalizeTaskTemplates(templates []TaskTemplate, types map[string]Type, relations map[string]Relation, requireExplicitFields bool) error {
	if len(templates) > maxTaskTemplates {
		return invalid("invalid_task_template", "项目最多可设置 40 个任务模板")
	}
	ids := make(map[string]bool, len(templates))
	createRules := make(map[taskTemplateCreateRuleKey]bool)
	for i := range templates {
		template := &templates[i]
		if requireExplicitFields && (template.ParentWorkflowID != "" || len(template.NodeDependencies) != 0) {
			return invalidTaskTemplateParentWorkflow()
		}
		if err := normalizeTaskTemplateHeader(template, types, ids, createRules); err != nil {
			return err
		}
		items := make(map[string]TaskTemplateItem, len(template.Items))
		for j := range template.Items {
			if err := normalizeTaskTemplateItem(&template.Items[j], types, items, requireExplicitFields); err != nil {
				return err
			}
		}
		if err := validateTaskTemplateDependencies(items); err != nil {
			return err
		}
		if requireExplicitFields && len(template.ScheduleRules) != 0 {
			if _, err := validateTaskTemplateNodeDependencies(*template, SpaceType{}, nil); err != nil {
				return err
			}
		}
		if err := validateTaskTemplateInitialLinks(*template, items, relations); err != nil {
			return err
		}
	}
	return nil
}

func normalizeTaskTemplateHeader(template *TaskTemplate, types map[string]Type, ids map[string]bool, createRules map[taskTemplateCreateRuleKey]bool) error {
	template.Name = strings.TrimSpace(template.Name)
	parent := types[template.ParentTypeID]
	if !configIdentifier.MatchString(template.ID) || ids[template.ID] ||
		!configText(template.Name, 120) || parent.ID == "" ||
		len(template.Items) == 0 || len(template.Items) > maxTaskTemplateItems {
		return invalid("invalid_task_template", "任务模板须有有效且唯一的标识、名称、父级类型和 1 至 50 个子任务")
	}
	ids[template.ID] = true
	if err := validateTaskTemplateNodeDependencyShape(*template); err != nil {
		return err
	}
	template.NodeDependencies = normalizeTaskTemplateNodeDependencies(template.NodeDependencies)
	if err := normalizeTaskTemplateScheduleRules(template); err != nil {
		return err
	}
	if condition := template.CreateCondition; condition != nil {
		return validateTaskTemplateCreateCondition(*template, *condition, parent, createRules)
	}
	if template.DefaultOnCreate {
		fallback := taskTemplateCreateRuleKey{parentTypeID: template.ParentTypeID, parentWorkflowID: template.ParentWorkflowID}
		if createRules[fallback] {
			return invalid("duplicate_default_task_template", "同一父级工作项类型和流程范围内只能有一个默认任务模板")
		}
		createRules[fallback] = true
	}
	return nil
}

func validateTaskTemplateCreateCondition(template TaskTemplate, condition TaskTemplateCreateCondition, parent Type, rules map[taskTemplateCreateRuleKey]bool) error {
	if template.DefaultOnCreate || condition.Priority < 1 || condition.Priority > 1000 {
		return invalid("invalid_task_template_create_condition", "按字段选用的任务模板须设置 1 至 1000 的优先级，且不能同时作为无条件默认模板")
	}
	fieldIndex := slices.IndexFunc(parent.Fields, func(field Field) bool { return field.ID == condition.FieldID })
	if fieldIndex < 0 || parent.Fields[fieldIndex].Kind != "select" ||
		!slices.ContainsFunc(parent.Fields[fieldIndex].Options, func(option Option) bool { return option.ID == condition.OptionID }) {
		return invalid("invalid_task_template_create_condition", "自动套用条件须使用父工作项类型已绑定的单选字段及该字段的有效选项")
	}
	priority := taskTemplateCreateRuleKey{parentTypeID: parent.ID, parentWorkflowID: template.ParentWorkflowID, priority: condition.Priority}
	match := taskTemplateCreateRuleKey{parentTypeID: parent.ID, parentWorkflowID: template.ParentWorkflowID, fieldID: condition.FieldID, optionID: condition.OptionID}
	if rules[match] {
		return invalid("duplicate_task_template_create_condition", "同一父级工作项类型和流程范围内不能重复使用相同的字段和选项")
	}
	if rules[priority] {
		return invalid("duplicate_task_template_create_priority", "同一父级工作项类型和流程范围内的条件任务模板须使用不同的优先级")
	}
	rules[priority], rules[match] = true, true
	return nil
}

func normalizeTaskTemplateItem(item *TaskTemplateItem, types map[string]Type, items map[string]TaskTemplateItem, requireExplicitFields bool) error {
	if item.ResourceID != "" && (requireExplicitFields || !configIdentifier.MatchString(item.ResourceID)) {
		return invalid("invalid_task_resource_reference", "子任务工序资源须使用当前业务定义中的有效资源标识")
	}
	if item.OwnerNodeID != "" && (requireExplicitFields || !configIdentifier.MatchString(item.OwnerNodeID)) {
		return invalidTaskTemplateOwnerNode()
	}
	kind := types[item.TypeID]
	if !configIdentifier.MatchString(item.ID) || items[item.ID].ID != "" || !kind.IsTask {
		return invalid("invalid_task_template_item", "模板子任务须有有效且唯一的标识，并选用子任务类型")
	}
	if err := normalizeTaskTemplateScheduleExclusions(item); err != nil {
		return err
	}
	title, err := normalizeTitle(item.Title)
	if err != nil {
		return err
	}
	item.Title = title
	if _, err := normalizeSchedule(&Schedule{EstimateMinutes: item.EstimateMinutes}); err != nil {
		return err
	}
	if item.DurationWorkdays != nil && (*item.DurationWorkdays < 1 || *item.DurationWorkdays > 366) {
		return invalid("invalid_task_template_duration", "基准工期须为 1 至 366 个工作日")
	}
	if item.AssigneeRoleID != "" && (requireExplicitFields || !configIdentifier.MatchString(item.AssigneeRoleID)) {
		return invalidTaskTemplateAssigneeRole()
	}
	if item.WorkflowID != "" && (requireExplicitFields || !configIdentifier.MatchString(item.WorkflowID)) {
		return invalidTaskTemplateWorkflow()
	}
	if item.WorkflowID == "" && requireExplicitFields {
		if err := validateTaskTemplateInitialStatus(*item, kind.Workflow.Statuses, kind.Workflow.InitialStatusID); err != nil {
			return err
		}
	}
	if err := validateTaskTemplateValues(kind, *item, requireExplicitFields); err != nil {
		return err
	}
	items[item.ID] = *item
	return nil
}

func invalidTaskTemplateAssigneeRole() error {
	return invalid("invalid_task_template_assignee_role", "子任务负责人角色须绑定到父级工作项类型的空间配置")
}

func invalidTaskTemplateWorkflow() error {
	return invalid("invalid_task_template_workflow", "子任务流程须绑定到子任务类型的空间配置")
}

func validateTaskTemplateInitialStatus(item TaskTemplateItem, statuses []WorkflowStatus, initialStatusID string) error {
	if len(item.DependsOn) != 0 && workflowStatusCategory(statuses, initialStatusID) != "todo" {
		return invalid("invalid_task_template_dependency", "存在前置任务的子任务须以待开始状态创建")
	}
	return nil
}

func validateTaskTemplateValues(kind Type, item TaskTemplateItem, requireExplicitFields bool) error {
	fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
	inputs := make(map[string]bool, len(item.InputFieldIDs))
	for _, id := range item.InputFieldIDs {
		if fields[id].Kind == formulaFieldKind {
			return readOnlyFormula()
		}
		if fields[id].ID == "" || inputs[id] {
			return invalid("invalid_task_template_input_fields", "可填写字段须属于所选子任务类型且不得重复")
		}
		inputs[id] = true
	}
	for _, field := range kind.Fields {
		if requireExplicitFields && field.Required && item.Values[field.ID] == nil && !inputs[field.ID] {
			return invalid("task_template_required_field", "请为模板子任务补齐必填字段")
		}
	}
	for id, raw := range item.Values {
		field, exists := fields[id]
		if !exists {
			return invalid("task_template_unknown_field", "任务模板字段不属于所选子任务类型")
		}
		if fieldValueReferencesMembers(field, raw) {
			return invalid("task_template_member_field_forbidden", "任务模板不能预填成员字段")
		}
		if field.Kind == attachmentFieldKind {
			return invalid("task_template_attachment_field_forbidden", "任务模板不能预填附件字段")
		}
		if err := validateSnapshotFieldValue(field, raw); err != nil {
			return err
		}
	}
	return nil
}

func normalizeTaskTemplateInput(principal Principal, input ApplyTaskTemplateInput) (ApplyTaskTemplateInput, error) {
	if principal.IsApplication() && (input.AssigneeIDs != nil || input.ItemAssignments != nil) {
		return ApplyTaskTemplateInput{}, applicationOperationForbidden()
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return ApplyTaskTemplateInput{}, invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	if err := validateExpectedRoleDefaultsRevision(input.ExpectedRoleDefaultsRevision); err != nil {
		return ApplyTaskTemplateInput{}, err
	}
	if expected := input.ExpectedBusinessLineDirectoryRevision; expected != nil && *expected < 0 {
		return ApplyTaskTemplateInput{}, invalid("invalid_revision", "预期业务线目录修订号须为非负整数")
	}
	if err := validateTaskTemplateScheduleOptions(input.AnchorDate, input.ScheduleDirection, input.ExpectedCalendarRevision); err != nil {
		return ApplyTaskTemplateInput{}, err
	}
	var err error
	input.AssigneeIDs, err = normalizeAssignees(input.AssigneeIDs)
	if err != nil {
		return ApplyTaskTemplateInput{}, err
	}
	input.ItemAssignments, err = normalizeTaskTemplateItemAssignments(input.ItemAssignments)
	if err != nil {
		return ApplyTaskTemplateInput{}, err
	}
	if len(input.ItemValues) > 50 {
		return ApplyTaskTemplateInput{}, invalidTaskTemplateItemValues()
	}
	for id, fields := range input.ItemValues {
		if !configIdentifier.MatchString(id) || len(fields) == 0 || len(fields) > 80 {
			return ApplyTaskTemplateInput{}, invalidTaskTemplateItemValues()
		}
		for fieldID, value := range fields {
			if !configIdentifier.MatchString(fieldID) || !validFieldJSON(value) || recordValueCleared(value) {
				return ApplyTaskTemplateInput{}, invalidTaskTemplateItemValues()
			}
		}
	}
	if len(input.ItemValues) == 0 {
		input.ItemValues = nil
	}
	return input, nil
}

func invalidTaskTemplateItemValues() error {
	return invalid("invalid_task_template_item_values", "每个子任务须填写 1 至 80 个模板允许的字段，字段值不能为 null")
}

func validateTaskTemplateInput(template TaskTemplate, input ApplyTaskTemplateInput) error {
	items := indexBy(template.Items, func(item TaskTemplateItem) string { return item.ID })
	for id := range input.ItemAssignments {
		if items[id].ID == "" {
			return invalid("invalid_task_template_item_assignments", "子任务指派须引用当前任务模板中的子任务标识")
		}
	}
	for id, values := range input.ItemValues {
		item := items[id]
		if item.ID == "" {
			return invalidTaskTemplateItemValues()
		}
		for fieldID := range values {
			if !slices.Contains(item.InputFieldIDs, fieldID) {
				return invalidTaskTemplateItemValues()
			}
		}
	}
	return nil
}

func validateTaskTemplateDependencies(items map[string]TaskTemplateItem) error {
	visiting := make(map[string]bool, len(items))
	visited := make(map[string]bool, len(items))
	var visit func(string) bool
	visit = func(id string) bool {
		if visiting[id] {
			return false
		}
		if visited[id] {
			return true
		}
		visiting[id] = true
		predecessors := make(map[string]bool, len(items[id].DependsOn))
		for _, predecessor := range items[id].DependsOn {
			if items[predecessor].ID == "" || predecessors[predecessor] || !visit(predecessor) {
				return false
			}
			predecessors[predecessor] = true
		}
		visiting[id], visited[id] = false, true
		return true
	}
	for id := range items {
		if !visit(id) {
			return invalid("invalid_task_template_dependency", "前置任务须属于同一模板，不得重复或形成循环")
		}
	}
	return nil
}

func statusCategory(workflow *Workflow, id string) string {
	return workflowStatusCategory(workflow.Statuses, id)
}

func workflowStatusCategory(statuses []WorkflowStatus, id string) string {
	for _, status := range statuses {
		if status.ID == id {
			return status.Category
		}
	}
	return ""
}
