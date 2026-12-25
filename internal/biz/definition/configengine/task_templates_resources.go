package configengine

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxTaskTemplates             = 40
	MaxTaskTemplateItems         = 50
	MaxProjectTaskResources      = 80
	MaxExpandedTaskResourceBytes = 4 << 20
)

type taskTemplateCreateRuleKey struct {
	parentTypeID     string
	parentWorkflowID string
	fieldID          string
	optionID         string
	priority         int
}

func NormalizeTaskTemplateNodeDependencies(dependencies []TaskTemplateNodeDependency) []TaskTemplateNodeDependency {
	cloned := slices.Clone(dependencies)
	for i := range cloned {
		cloned[i].ScheduleLinked = normalizePresetScheduleLink(cloned[i].ScheduleLinked)
	}
	return cloned
}

func NormalizeTaskTemplateScheduleExclusions(item *TaskTemplateItem) error {
	if len(item.ScheduleExcludedPredecessorIDs) == 0 {
		item.ScheduleExcludedPredecessorIDs = nil
		return nil
	}
	if len(item.ScheduleExcludedPredecessorIDs) >= MaxTaskTemplateItems ||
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

func NormalizeTaskTemplateDraftEdits(templates []TaskTemplate) error {
	for i := range templates {
		pack := &templates[i]
		if err := configmodel.ValidateTaskTemplateNodeDependencyShape(*pack); err != nil {
			return err
		}
		if err := configmodel.NormalizeTaskTemplateScheduleRules(pack); err != nil {
			return err
		}
		pack.Items = slices.Clone(pack.Items)
		for j := range pack.Items {
			if nodeID := pack.Items[j].OwnerNodeID; nodeID != "" && !configIdentifier.MatchString(nodeID) {
				return configmodel.InvalidTaskTemplateOwnerNode()
			}
			if err := NormalizeTaskTemplateScheduleExclusions(&pack.Items[j]); err != nil {
				return err
			}
		}
		pack.NodeDependencies = NormalizeTaskTemplateNodeDependencies(pack.NodeDependencies)
	}
	return nil
}

func NormalizeTaskTemplates(templates []TaskTemplate, types map[string]Type, relations map[string]Relation) error {
	if len(templates) > MaxTaskTemplates {
		return invalid("invalid_task_template", "项目最多可设置 40 个任务模板")
	}
	ids := make(map[string]bool, len(templates))
	createRules := make(map[taskTemplateCreateRuleKey]bool)
	for i := range templates {
		template := &templates[i]
		if err := normalizeTaskTemplateHeader(template, types, ids, createRules); err != nil {
			return err
		}
		items := make(map[string]TaskTemplateItem, len(template.Items))
		for j := range template.Items {
			if err := NormalizeTaskTemplateItem(&template.Items[j], types, items); err != nil {
				return err
			}
		}
		if err := ValidateTaskTemplateDependencies(items); err != nil {
			return err
		}
		if err := configmodel.ValidateTaskTemplateInitialLinks(*template, items, relations); err != nil {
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
		len(template.Items) == 0 || len(template.Items) > MaxTaskTemplateItems {
		return invalid("invalid_task_template", "任务模板须有有效且唯一的标识、名称、父级类型和 1 至 50 个子任务")
	}
	ids[template.ID] = true
	if err := configmodel.ValidateTaskTemplateNodeDependencyShape(*template); err != nil {
		return err
	}
	template.NodeDependencies = NormalizeTaskTemplateNodeDependencies(template.NodeDependencies)
	if err := configmodel.NormalizeTaskTemplateScheduleRules(template); err != nil {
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

func NormalizeTaskTemplateItem(item *TaskTemplateItem, types map[string]Type, items map[string]TaskTemplateItem) error {
	if item.ResourceID != "" && !configIdentifier.MatchString(item.ResourceID) {
		return invalid("invalid_task_resource_reference", "子任务工序资源须使用当前业务定义中的有效资源标识")
	}
	if item.OwnerNodeID != "" && !configIdentifier.MatchString(item.OwnerNodeID) {
		return configmodel.InvalidTaskTemplateOwnerNode()
	}
	kind := types[item.TypeID]
	if !configIdentifier.MatchString(item.ID) || items[item.ID].ID != "" || !kind.IsTask {
		return invalid("invalid_task_template_item", "模板子任务须有有效且唯一的标识，并选用子任务类型")
	}
	if err := NormalizeTaskTemplateScheduleExclusions(item); err != nil {
		return err
	}
	title, err := normalizeRecordTitle(item.Title)
	if err != nil {
		return err
	}
	item.Title = title
	if _, err := planningmodel.NormalizeSchedule(&Schedule{EstimateMinutes: item.EstimateMinutes}); err != nil {
		return err
	}
	if item.DurationWorkdays != nil && (*item.DurationWorkdays < 1 || *item.DurationWorkdays > 366) {
		return invalid("invalid_task_template_duration", "基准工期须为 1 至 366 个工作日")
	}
	if item.AssigneeRoleID != "" && !configIdentifier.MatchString(item.AssigneeRoleID) {
		return invalidTaskTemplateAssigneeRole()
	}
	if item.WorkflowID != "" && !configIdentifier.MatchString(item.WorkflowID) {
		return invalidTaskTemplateWorkflow()
	}
	if err := validateTaskTemplateValues(kind, *item); err != nil {
		return err
	}
	items[item.ID] = *item
	return nil
}

func invalidTaskTemplateAssigneeRole() error {
	return invalid("invalid_task_template_assignee_role", "子任务负责人角色须绑定到父级工作项类型的项目配置")
}

func invalidTaskTemplateWorkflow() error {
	return invalid("invalid_task_template_workflow", "子任务流程须绑定到子任务类型的项目配置")
}

func validateTaskTemplateInitialStatus(item TaskTemplateItem, statuses []WorkflowStatus, initialStatusID string) error {
	if len(item.DependsOn) != 0 && workitemmodel.WorkflowStatusCategory(statuses, initialStatusID) != "todo" {
		return invalid("invalid_task_template_dependency", "存在前置任务的子任务须以待开始状态创建")
	}
	return nil
}

func validateTaskTemplateValues(kind Type, item TaskTemplateItem) error {
	fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
	inputs := make(map[string]bool, len(item.InputFieldIDs))
	for _, id := range item.InputFieldIDs {
		if fields[id].Kind == FormulaFieldKind {
			return formulaexpr.ReadOnlyFormula()
		}
		if fields[id].ID == "" || inputs[id] {
			return invalid("invalid_task_template_input_fields", "可填写字段须属于所选子任务类型且不得重复")
		}
		inputs[id] = true
	}
	for id, raw := range item.Values {
		field, exists := fields[id]
		if !exists {
			return invalid("task_template_unknown_field", "任务模板字段不属于所选子任务类型")
		}
		if FieldValueReferencesMembers(field, raw) {
			return invalid("task_template_member_field_forbidden", "任务模板不能预填成员字段")
		}
		if field.Kind == AttachmentFieldKind {
			return invalid("task_template_attachment_field_forbidden", "任务模板不能预填附件字段")
		}
		if err := workitemmodel.ValidateSnapshotFieldValue(field, raw); err != nil {
			return err
		}
		if err := workitemmodel.ValidateFieldValueOptionAvailability(field, nil, raw); err != nil {
			return err
		}
	}
	return nil
}

func ValidateTaskTemplateDependencies(items map[string]TaskTemplateItem) error {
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

func NormalizeProjectTaskResources(resources []ProjectTaskResource) error {
	if len(resources) > MaxProjectTaskResources {
		return invalid("task_resource_limit", "最多可配置 80 个工序资源")
	}
	registry := make(map[string]bool, len(resources)*2)
	for i := range resources {
		resource := &resources[i]
		if !registerProjectDefinition(registry, resource.ID, resource.Key, &resource.Name) ||
			!configIdentifier.MatchString(resource.TypeID) ||
			(resource.WorkflowID != "" && !configIdentifier.MatchString(resource.WorkflowID)) ||
			!validDefinitionIDs(resource.InputFieldIDs, 80) || len(resource.Values) > 80 {
			return invalid("invalid_task_resource", "工序资源须有有效的名称、唯一标识和键，以及有效的工作项、流程和字段标识")
		}
		for id, raw := range resource.Values {
			if !configIdentifier.MatchString(id) || !json.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return invalid("invalid_task_resource_values", "工序资源的预填值须使用有效字段标识和非空 JSON 值")
			}
		}
		if _, err := planningmodel.NormalizeSchedule(&Schedule{EstimateMinutes: resource.EstimateMinutes}); err != nil {
			return err
		}
	}
	return nil
}

func VisitProjectTaskResourceIssues(config ProjectDefinition, visit ProjectPublicationIssueVisitor) bool {
	if len(config.TaskResources) == 0 {
		return false
	}
	types := indexBy(config.Types, func(item ProjectWorkItemType) string { return item.ID })
	fields := indexBy(config.Fields, func(item ProjectField) string { return item.ID })
	workflows := indexBy(config.Workflows, func(item ProjectWorkflow) string { return item.ID })
	for _, resource := range config.TaskResources {
		kind := types[resource.TypeID]
		location := TemplatePublicationLocation{Section: "taskResources", ID: resource.ID, Name: resource.Name}
		if !kind.IsTask {
			if visit(invalid("invalid_task_resource_type", "工序资源须选用子任务类型"), location) {
				return true
			}
			continue
		}
		if resource.WorkflowID != "" && (workflows[resource.WorkflowID].ID == "" || !slices.Contains(kind.WorkflowIDs, resource.WorkflowID)) {
			if visit(invalid("invalid_task_resource_workflow", "工序资源的流程须绑定到所选子任务类型"), location) {
				return true
			}
		}
		bound := Type{ID: kind.ID, IsTask: true}
		for _, binding := range kind.FieldBindings {
			if field, exists := fields[binding.FieldID]; exists {
				bound.Fields = append(bound.Fields, binding.AsProjectField(field))
			}
		}
		if err := validateTaskTemplateValues(bound, TaskTemplateItem{Values: resource.Values, InputFieldIDs: resource.InputFieldIDs}); err != nil &&
			visit(err, location) {
			return true
		}
	}
	return false
}

func TaskResourceIndex(definition *ProjectDefinition) map[string]ProjectTaskResource {
	if definition == nil || len(definition.TaskResources) == 0 {
		return nil
	}
	return indexBy(definition.TaskResources, func(item ProjectTaskResource) string { return item.ID })
}

func ApplyTaskResource(item *TaskTemplateItem, resources map[string]ProjectTaskResource) error {
	if item.ResourceID == "" {
		return nil
	}
	resource, ok := resources[item.ResourceID]
	if !ok {
		return invalid("invalid_task_resource_reference", "子任务「"+item.Title+"」引用了当前业务定义中不存在的工序资源")
	}
	item.TypeID = resource.TypeID
	item.WorkflowID = resource.WorkflowID
	item.InputFieldIDs = slices.Clone(resource.InputFieldIDs)
	item.Values = maps.Clone(resource.Values)
	if resource.EstimateMinutes == nil {
		item.EstimateMinutes = nil
	} else {
		estimate := *resource.EstimateMinutes
		item.EstimateMinutes = &estimate
	}
	return nil
}

func MaterializeTaskTemplateResources(templates []TaskTemplate, definition *ProjectDefinition, strict bool) ([]TaskTemplate, error) {
	resources := TaskResourceIndex(definition)
	sizes := make(map[string]int)
	var expandedBytes int
	var result []TaskTemplate
	for i, template := range templates {
		cloned := false
		for j, item := range template.Items {
			if item.ResourceID == "" {
				continue
			}
			if !configIdentifier.MatchString(item.ResourceID) {
				return nil, invalid("invalid_task_resource_reference", "子任务工序资源须使用当前业务定义中的有效资源标识")
			}
			if err := ApplyTaskResource(&item, resources); err != nil {
				if strict {
					return nil, err
				}
				continue
			}
			size, ok := sizes[item.ResourceID]
			if !ok {
				body, err := json.Marshal(resources[item.ResourceID])
				if err != nil {
					return nil, err
				}
				size = len(body)
				sizes[item.ResourceID] = size
			}
			expandedBytes += size
			if expandedBytes > MaxExpandedTaskResourceBytes {
				return nil, invalid("task_resource_expansion_limit", "任务模板展开后的工序资源总量超出 4 MiB 上限")
			}
			if result == nil {
				result = slices.Clone(templates)
			}
			if !cloned {
				result[i].Items = slices.Clone(template.Items)
				cloned = true
			}
			result[i].Items[j] = item
		}
	}
	if result != nil {
		return result, nil
	}
	return templates, nil
}

func StripLinkedTaskResourceFields(item *TaskTemplateItem) {
	if item.ResourceID != "" {
		item.TypeID, item.WorkflowID = "", ""
		item.InputFieldIDs, item.Values, item.EstimateMinutes = nil, nil, nil
	}
}
