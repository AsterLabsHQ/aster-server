package configengine

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxAutomationTemplates          = automationmodel.MaxAutomationTemplates
	MaxAutomationActions            = automationmodel.MaxAutomationActions
	MaxAutomationConditions         = automationmodel.MaxAutomationConditions
	MaxAutomationConditionListItems = automationmodel.MaxAutomationConditionListItems
	MaxAutomationConditionTextRunes = automationmodel.MaxAutomationConditionTextRunes
	MaxMetricDigestCharts           = automationmodel.MaxMetricDigestCharts
	MaxMetricDigestMembers          = automationmodel.MaxMetricDigestMembers

	MaxNotificationTemplateCharacters = 500
	MaxNotificationTemplateReferences = 20
	MaxNotificationTemplateParagraphs = 20

	AutomationDeadlineEventType        = "work_item.date_reached"
	AutomationDeadlinePlannedDueDate   = "planned_due_date"
	AutomationDeadlineDateField        = "date_field"
	AutomationDeadlineNodePlannedStart = "node_planned_start"
	AutomationDeadlineNodePlannedDue   = "node_planned_due"
	AutomationDwellEventType           = "work_item.dwell_elapsed"
	AutomationDwellStatus              = "status"
	AutomationDwellNode                = "node"
	AutomationCollectionEventType      = "automation.collection_scheduled"
	AutomationRecurringScheduledEvent  = "automation.recurring_scheduled"
	AutomationCollectionDay            = "day"
	AutomationCollectionWeek           = "week"
	AutomationCollectionMonth          = "month"
	AutomationTransitionStatus         = "transition_status"
	AutomationSetDates                 = "set_dates"
	AutomationSetAssignees             = automationmodel.AutomationSetAssignees
	AutomationSendNotification         = "send_notification"
	AutomationSendChannelMessage       = "send_channel_message"
	AutomationSendMetricDigest         = "send_metric_digest"

	AutomationNotificationMembers              = "members"
	AutomationNotificationRoles                = "roles"
	AutomationNotificationRecordAssignees      = "record_assignees"
	AutomationNotificationTriggerNodeAssignees = "trigger_node_assignees"
	AutomationNotificationActiveNodeAssignees  = "active_node_assignees"
	AutomationNotificationFollowers            = "followers"
	AutomationNotificationCreator              = "creator"
	AutomationNotificationTriggerActor         = "trigger_actor"

	AutomationCollectionFilterStatus         = "status"
	AutomationCollectionFilterStatusCategory = "status_category"
	AutomationCollectionFilterActiveNode     = "active_node"
	AutomationCollectionFilterWorkflowNode   = "workflow_node"
	AutomationCollectionFilterDateWindow     = "date_window"
	AutomationCollectionDatePlannedStart     = "planned_start_date"
	AutomationCollectionDatePlannedDue       = "planned_due_date"
	AutomationCollectionDateField            = "date_field"
	AutomationCollectionDateNodePlannedStart = "node_planned_start_date"
	AutomationCollectionDateNodePlannedDue   = "node_planned_due_date"
	AutomationCollectionDateNodeCompleted    = "node_completed_date"

	RecordAssigneesChangedEvent = "work_item.assignees_changed"
)

func invalidAutomationDefinition(message string) error {
	return invalid("invalid_automation_definition", message)
}

func NormalizeAutomationTemplates(templates []AutomationTemplate) error {
	return automationmodel.NormalizeAutomationTemplates(templates, ValidateAutomationRuleShape)
}

func NormalizeAutomationTemplate(preset *AutomationTemplate, seen map[string]bool) error {
	return automationmodel.NormalizeAutomationTemplate(preset, seen, ValidateAutomationRuleShape)
}

func ValidateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition) error {
	return validateAutomationTemplates(templates, types, definition, nil)
}

func validateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition, add func(error, TemplatePublicationLocation)) error {
	if err := NormalizeAutomationTemplates(templates); err != nil || len(templates) == 0 {
		return err
	}
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	for _, preset := range templates {
		if err := validateAutomationTemplateReferences(preset, kinds, definition); err != nil {
			if add == nil {
				return err
			}
			add(err, TemplatePublicationLocation{Section: "automationTemplates", ID: preset.ID, Name: preset.Name})
		}
	}
	return nil
}

func validateAutomationTemplateReferences(preset AutomationTemplate, kinds map[string]Type, definition *ProjectDefinition) error {
	if err := ValidateAutomationRuleReferences(kinds, definition, preset.Trigger, preset.EffectiveConditionMatch(), preset.Conditions, preset.EffectiveActions()); err != nil {
		return AutomationTemplateError(preset.ID, err)
	}
	return nil
}

func CollectProjectAutomationIssues(config ProjectConfig, definition *ProjectDefinition, rules []automationmodel.AutomationRule, add func(error, TemplatePublicationLocation)) {
	if err := validateAutomationTemplates(config.AutomationTemplates, config.Types, definition, add); err != nil {
		add(err, TemplatePublicationLocation{Section: "automationTemplates"})
	}
	if len(rules) == 0 {
		return
	}
	// Existing rules only block publication when their actions would write unavailable options.
	fields := make(map[string]map[string]Field, len(config.Types))
	for _, kind := range config.Types {
		fields[kind.ID] = indexBy(kind.Fields, func(field Field) string { return field.ID })
	}
	for _, rule := range rules {
		location := TemplatePublicationLocation{Section: "automationRules", ID: rule.ID, Name: rule.Name}
		for _, action := range rule.EffectiveActions() {
			target := fields[automationActionTarget(rule.Trigger, action)]
			if len(target) == 0 {
				continue
			}
			for _, id := range slices.Sorted(maps.Keys(action.Values)) {
				if field, ok := target[id]; ok {
					if err := workitemmodel.ValidateFieldValueOptionAvailability(field, nil, action.Values[id]); err != nil {
						add(err, location)
					}
				}
			}
		}
	}
}

func automationActionTarget(trigger AutomationTrigger, action AutomationAction) string {
	switch action.Kind {
	case "set_fields":
		return trigger.TypeID
	case "create_record":
		return action.TypeID
	default:
		return ""
	}
}

func fieldUnavailableOptions(field Field) map[string]bool {
	switch field.Kind {
	case "select", "multi_select":
		disabled := configmodel.OptionEffectivelyDisabled(field.Options)
		parents := configmodel.OptionHasChildren(field.Options)
		if len(disabled) == 0 && len(parents) == 0 {
			return nil
		}
		unavailable := make(map[string]bool, len(disabled)+len(parents))
		for id := range disabled {
			unavailable[id] = true
		}
		for id := range parents {
			unavailable[id] = true
		}
		return unavailable
	case workitemmodel.CompoundFieldKind:
		var unavailable map[string]bool
		for _, child := range field.Children {
			if child.Kind != "select" && child.Kind != "multi_select" {
				continue
			}
			for id := range fieldUnavailableOptions(child.AsField()) {
				if unavailable == nil {
					unavailable = make(map[string]bool)
				}
				unavailable[child.ID+"\x00"+id] = true
			}
		}
		return unavailable
	default:
		return nil
	}
}

func HasNewlyUnavailableOptions(previous, next ProjectConfig) bool {
	prevTypes := indexBy(previous.Types, func(kind Type) string { return kind.ID })
	for _, nextKind := range next.Types {
		prevFields := indexBy(prevTypes[nextKind.ID].Fields, func(field Field) string { return field.ID })
		for _, nextField := range nextKind.Fields {
			nextUnavailable := fieldUnavailableOptions(nextField)
			if len(nextUnavailable) == 0 {
				continue
			}
			prevUnavailable := fieldUnavailableOptions(prevFields[nextField.ID])
			for key := range nextUnavailable {
				if !prevUnavailable[key] {
					return true
				}
			}
		}
	}
	return false
}

func AutomationTemplateError(id string, err error) error {
	return automationmodel.TemplateError(id, err)
}

func ValidateNotificationTemplate(template *NotificationTemplate, fields []Field, checkReferences bool) error {
	if template == nil || !configText(template.Title, MaxNotificationTemplateCharacters) ||
		len(template.Paragraphs) > MaxNotificationTemplateParagraphs || len(template.Fields) > MaxNotificationTemplateReferences {
		return invalidAutomationDefinition("通知模板须填写标题，并遵守段落和字段数量上限")
	}
	var characters int
	references := len(template.Fields)
	checkField := func(id string) error {
		if !configIdentifier.MatchString(id) {
			return invalidAutomationDefinition("通知模板字段标识无效")
		}
		if checkReferences && !slices.ContainsFunc(fields, func(field Field) bool { return field.ID == id }) {
			return invalidAutomationDefinition("通知模板引用的字段未绑定到触发工作项类型")
		}
		return nil
	}
	for _, value := range append([]string{template.Title}, template.Paragraphs...) {
		if !utf8.ValidString(value) || !configText(value, MaxNotificationTemplateCharacters) {
			return invalidAutomationDefinition("通知模板标题和段落须为有效的非空文本")
		}
		characters += utf8.RuneCountInString(value)
		parts, err := notificationmodel.ParseTemplateText(value)
		if err != nil {
			return err
		}
		for _, part := range parts {
			if part.Reference == "" {
				continue
			}
			references++
			if id, field := strings.CutPrefix(part.Reference, "field."); field {
				if err := checkField(id); err != nil {
					return err
				}
			}
		}
	}
	for _, field := range template.Fields {
		if !utf8.ValidString(field.Label) || !configText(field.Label, MaxNotificationTemplateCharacters) {
			return invalidAutomationDefinition("通知模板字段须填写有效标签")
		}
		characters += utf8.RuneCountInString(field.Label) + utf8.RuneCountInString(field.FieldID)
		if err := checkField(field.FieldID); err != nil {
			return err
		}
	}
	if characters > MaxNotificationTemplateCharacters || references > MaxNotificationTemplateReferences {
		return invalidAutomationDefinition("通知模板限 500 字和 20 个引用")
	}
	return nil
}

func ValidateMetricDigestAutomation(trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	if trigger.EventType != AutomationRecurringScheduledEvent || action.Kind != AutomationSendMetricDigest || trigger.Schedule == nil ||
		trigger.TypeID != "" || trigger.FieldID != "" || trigger.StatusID != "" || trigger.WorkflowID != "" ||
		trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.IncludeImported || trigger.Deadline != nil || trigger.Dwell != nil || trigger.Collection != nil || len(conditions) != 0 {
		return invalidAutomationDefinition("度量摘要仅支持定时循环，不能选择工作项或设置触发筛选")
	}
	if err := validateAutomationSchedule(*trigger.Schedule); err != nil {
		return err
	}
	if len(action.Charts) == 0 || len(action.Charts) > MaxMetricDigestCharts || action.TypeID != "" || action.Title != "" ||
		action.Values != nil || action.StartDate != nil || action.DueDate != nil ||
		action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" ||
		action.Recipients != nil || action.NotificationTemplate != nil || action.Assignees != nil {
		return invalidAutomationDefinition("度量摘要须选择 1 至 10 张已保存图表和一个发送目标")
	}
	charts := make(map[string]bool, len(action.Charts))
	for _, ref := range action.Charts {
		if ref.Kind == MetricChartDetailOwner || charts[ref.ChartID] || ValidateMetricChartRef(ref) != nil {
			return invalidAutomationDefinition("度量摘要须引用不同的项目视图、全景视图或看板图表")
		}
		charts[ref.ChartID] = true
	}
	if action.ChannelID != "" {
		if action.MemberIDs != nil || !validNotificationChannelID(action.ChannelID) {
			return invalidAutomationDefinition("度量摘要须选择一个有效的渠道，或者选择成员收件人")
		}
	} else if len(action.MemberIDs) == 0 || !validDefinitionIDs(action.MemberIDs, MaxMetricDigestMembers) {
		return invalidAutomationDefinition("度量摘要须选择 1 至 50 位不同的成员收件人，或者选择一个渠道")
	}
	return nil
}

func ValidateAutomationCollectionFilters(filters []AutomationCollectionFilter) error {
	for _, filter := range filters {
		if err := validateAutomationCollectionFilter(filter); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationCollectionFilter(filter AutomationCollectionFilter) error {
	switch filter.Kind {
	case AutomationCollectionFilterStatus:
		if !validAutomationCollectionFilterOperator(filter.Operator) || len(filter.StatusIDs) == 0 ||
			!validDefinitionIDs(filter.StatusIDs, 50) || (filter.WorkflowID != "" && !configIdentifier.MatchString(filter.WorkflowID)) {
			return invalidAutomationDefinition("状态筛选须选择包含或排除，以及 1 至 50 个不同状态")
		}
		filter.Operator, filter.WorkflowID, filter.StatusIDs = "", "", nil
	case AutomationCollectionFilterStatusCategory:
		if !validAutomationCollectionFilterOperator(filter.Operator) || len(filter.Categories) == 0 || !validDefinitionIDs(filter.Categories, 3) {
			return invalidAutomationDefinition("状态类别筛选须选择包含或排除，以及至少一个不同类别")
		}
		for _, category := range filter.Categories {
			if category != "todo" && category != "in_progress" && category != "done" {
				return invalidAutomationDefinition("请选择有效的状态类别")
			}
		}
		filter.Operator, filter.Categories = "", nil
	case AutomationCollectionFilterActiveNode, AutomationCollectionFilterWorkflowNode:
		if !configIdentifier.MatchString(filter.WorkflowID) || len(filter.NodeIDs) == 0 || !validDefinitionIDs(filter.NodeIDs, 50) {
			return invalidAutomationDefinition("节点筛选须选择节点流及其中 1 至 50 个不同节点")
		}
		filter.WorkflowID, filter.NodeIDs = "", nil
	case AutomationCollectionFilterDateWindow:
		if filter.FromDays == nil || filter.ToDays == nil || *filter.FromDays < -365 || *filter.ToDays > 365 || *filter.FromDays > *filter.ToDays {
			return invalidAutomationDefinition("日期窗口须填写从 -365 至 365 天且顺序正确的起止偏移")
		}
		switch filter.Source {
		case AutomationCollectionDatePlannedStart, AutomationCollectionDatePlannedDue:
		case AutomationCollectionDateField:
			if !configIdentifier.MatchString(filter.FieldID) {
				return invalidAutomationDefinition("日期窗口须选择日期字段")
			}
			filter.FieldID = ""
		case AutomationCollectionDateNodePlannedStart, AutomationCollectionDateNodePlannedDue, AutomationCollectionDateNodeCompleted:
			if !configIdentifier.MatchString(filter.WorkflowID) || !configIdentifier.MatchString(filter.NodeID) {
				return invalidAutomationDefinition("节点日期窗口须选择节点流及单个节点")
			}
			filter.WorkflowID, filter.NodeID = "", ""
		default:
			return invalidAutomationDefinition("请选择日期窗口的日期来源")
		}
		filter.Source, filter.FromDays, filter.ToDays = "", nil, nil
	default:
		return invalidAutomationDefinition("请选择支持的定时集合筛选类型")
	}
	if filter.Operator != "" || filter.WorkflowID != "" || filter.StatusIDs != nil || filter.Categories != nil || filter.NodeIDs != nil ||
		filter.Source != "" || filter.FromDays != nil || filter.ToDays != nil || filter.FieldID != "" || filter.NodeID != "" {
		return invalidAutomationDefinition("定时集合筛选包含与所选类型或日期来源不兼容的选项")
	}
	return nil
}

func validAutomationCollectionFilterOperator(operator string) bool {
	return operator == "in" || operator == "not_in"
}

func AutomationCollectionFilterNeedsWorkflow(filter AutomationCollectionFilter) bool {
	return filter.Kind == AutomationCollectionFilterStatus || filter.WorkflowID != ""
}

func ValidateAutomationCollectionFilterReferences(filters []AutomationCollectionFilter, source Type, fields map[string]Field,
	definition *ProjectDefinition, checkWorkflow bool) error {
	for _, filter := range filters {
		if filter.Kind == AutomationCollectionFilterDateWindow && filter.Source == AutomationCollectionDateField {
			field := fields[filter.FieldID]
			if !automationFieldReadable(field) || field.Kind != "date" {
				return invalidAutomationDefinition("日期窗口须使用项目公开可读的实际日期字段")
			}
		}
	}
	if !checkWorkflow || !slices.ContainsFunc(filters, AutomationCollectionFilterNeedsWorkflow) {
		return nil
	}
	var workflowIDs []string
	if definition != nil {
		kind, err := workitemmodel.ConfiguredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	for _, filter := range filters {
		if !AutomationCollectionFilterNeedsWorkflow(filter) {
			continue
		}
		if len(workflowIDs) == 0 && filter.Kind == AutomationCollectionFilterStatus && filter.WorkflowID == "" &&
			source.Workflow != nil && automationWorkflowContainsCollectionStatuses(source.Workflow.Statuses, filter.StatusIDs) {
			continue
		}
		if !slices.Contains(workflowIDs, filter.WorkflowID) {
			return invalidAutomationDefinition("工作流筛选须选择工作项类型所绑定的工作流")
		}
		index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == filter.WorkflowID })
		if index < 0 {
			return invalidAutomationDefinition("请选择已配置的筛选工作流")
		}
		workflow := definition.Workflows[index]
		if filter.Kind == AutomationCollectionFilterStatus {
			if !automationWorkflowContainsCollectionStatuses(workflow.Statuses, filter.StatusIDs) {
				return invalidAutomationDefinition("状态筛选所选状态须属于同一个适用工作流")
			}
		} else if workflow.NodeFlow == nil || !automationWorkflowContainsTriggerNodes(workflow.NodeFlow,
			AutomationTrigger{NodeID: filter.NodeID, NodeIDs: filter.NodeIDs}) {
			return invalidAutomationDefinition("节点筛选所选节点须属于指定的节点流")
		}
	}
	return nil
}

func automationWorkflowContainsCollectionStatuses(statuses []WorkflowStatus, ids []string) bool {
	for _, id := range ids {
		if !slices.ContainsFunc(statuses, func(status WorkflowStatus) bool { return status.ID == id }) {
			return false
		}
	}
	return true
}

func ValidateAutomationTriggerShape(trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	return ValidateAutomationRuleShape(trigger, "", conditions, []AutomationAction{action})
}

func ValidateAutomationRuleShape(trigger AutomationTrigger, conditionMatch string, conditions []AutomationCondition, actions []AutomationAction) error {
	matchMode, err := automationmodel.NormalizeConditionMatch(conditionMatch)
	if err != nil {
		return err
	}
	if len(actions) < 1 || len(actions) > MaxAutomationActions {
		return invalidAutomationDefinition("自动化动作数量须为 1 至 10 个")
	}
	hasMetricDigest := slices.ContainsFunc(actions, func(action AutomationAction) bool { return action.Kind == AutomationSendMetricDigest })
	if trigger.EventType == AutomationRecurringScheduledEvent || hasMetricDigest {
		if len(actions) != 1 || matchMode != automationmodel.ConditionMatchAll {
			return invalidAutomationDefinition("度量摘要仅支持单个摘要动作，且不支持多步骤或条件匹配")
		}
		return ValidateMetricDigestAutomation(trigger, conditions, actions[0])
	}
	if trigger.Schedule != nil {
		return invalidAutomationDefinition("定时循环、度量图表和直接收件人仅用于度量摘要")
	}
	if trigger.Dwell != nil && trigger.EventType != AutomationDwellEventType {
		return invalidAutomationDefinition("只有停留时长触发器可以配置停留条件")
	}
	if trigger.Collection != nil && trigger.EventType != AutomationCollectionEventType {
		return invalidAutomationDefinition("只有定时集合触发器可以配置集合时间表")
	}
	if trigger.IncludeImported && trigger.EventType != "work_item.created" {
		return invalidAutomationDefinition("只有工作项创建触发器可以配置包含批量导入")
	}
	if trigger.NodeIDs != nil {
		if err := validateAutomationNodeIDs(trigger); err != nil {
			return err
		}
	}
	switch trigger.EventType {
	case "work_item.created", "work_item.updated", "work_item.status_changed", "work_item.node_completed",
		"work_item.node_activated", RecordAssigneesChangedEvent:
		if trigger.Deadline != nil {
			return invalidAutomationDefinition("只有日期到达触发器可以配置日期、偏移、时间和时区")
		}
	case AutomationDeadlineEventType:
		if err := validateAutomationDeadlineTrigger(trigger); err != nil {
			return err
		}
	case AutomationDwellEventType:
		if err := validateAutomationDwellTrigger(trigger); err != nil {
			return err
		}
	case AutomationCollectionEventType:
		if err := validateAutomationCollectionTrigger(trigger, conditions); err != nil {
			return err
		}
	default:
		return invalidAutomationDefinition("请选择受支持的工作项触发事件")
	}
	if trigger.FieldID != "" && trigger.EventType != "work_item.updated" && trigger.EventType != AutomationDeadlineEventType {
		return invalidAutomationDefinition("只有工作项更新事件可按变更字段触发")
	}
	if trigger.StatusID != "" && trigger.EventType != "work_item.status_changed" && trigger.EventType != AutomationDwellEventType {
		return invalidAutomationDefinition("只有状态流转事件可按目标状态触发")
	}
	if (trigger.NodeID != "" || trigger.WorkflowID != "") && trigger.EventType != "work_item.node_completed" &&
		trigger.EventType != "work_item.node_activated" && !automationmodel.IsScheduledTrigger(trigger) {
		return invalidAutomationDefinition("只有节点激活或完成事件可按工作流或节点触发")
	}
	if !configIdentifier.MatchString(trigger.TypeID) || len(conditions) > MaxAutomationConditions {
		return invalidAutomationDefinition("请选择触发工作项类型，检查条件与字段数量")
	}
	for _, condition := range conditions {
		if !validAutomationConditionShape(condition) {
			return invalidAutomationDefinition("条件须填写有效的字段或内置属性、运算符及比较值")
		}
	}
	if trigger.Deadline != nil && trigger.Deadline.Recurrence != nil {
		for _, condition := range trigger.Deadline.Recurrence.StopWhen {
			if !validAutomationConditionShape(condition) {
				return invalidAutomationDefinition("停止条件须填写有效的字段或内置属性、运算符及比较值")
			}
		}
	}
	expectedStatusID := trigger.StatusID
	seenTransition := false
	transitionWorkflowID := ""
	notificationCount, channelCount := 0, 0
	for _, action := range actions {
		if action.Charts != nil || action.MemberIDs != nil {
			return invalidAutomationDefinition("定时循环、度量图表和直接收件人仅用于度量摘要")
		}
		if len(action.Values) > 80 {
			return invalidAutomationDefinition("请选择触发工作项类型，检查条件与字段数量")
		}
		if action.Kind == AutomationSendNotification {
			notificationCount++
			if notificationCount > 1 {
				return invalidAutomationDefinition("每条规则最多包含一个站内通知动作")
			}
		}
		if action.Kind == AutomationSendChannelMessage {
			channelCount++
			if channelCount > 1 {
				return invalidAutomationDefinition("每条规则最多包含一个外部渠道通知动作")
			}
		}
		if err := validateAutomationActionShape(trigger, action, expectedStatusID, seenTransition, transitionWorkflowID); err != nil {
			return err
		}
		if action.Kind == AutomationTransitionStatus {
			expectedStatusID = action.ToStatusID
			seenTransition = true
			transitionWorkflowID = action.WorkflowID
		}
	}
	return nil
}

func validAutomationConditionShape(condition AutomationCondition) bool {
	if (condition.FieldID == "") == (condition.Property == "") {
		return false
	}
	if condition.FieldID != "" && !configIdentifier.MatchString(condition.FieldID) {
		return false
	}
	if condition.Property != "" {
		switch condition.Property {
		case automationmodel.ConditionPropertyStatus, automationmodel.ConditionPropertyAssignee,
			automationmodel.ConditionPropertyType, automationmodel.ConditionPropertyDueDate:
		default:
			return false
		}
	}
	hasEquals := len(bytes.TrimSpace(condition.Equals)) > 0
	hasValue := len(bytes.TrimSpace(condition.Value)) > 0
	if hasEquals && hasValue {
		return false
	}
	switch condition.EffectiveOperator() {
	case automationmodel.ConditionOperatorEquals:
		return hasEquals || hasValue
	case automationmodel.ConditionOperatorNotEquals, automationmodel.ConditionOperatorAnyOf,
		automationmodel.ConditionOperatorNoneOf, automationmodel.ConditionOperatorGreater,
		automationmodel.ConditionOperatorLess, automationmodel.ConditionOperatorContains:
		return !hasEquals && hasValue
	case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
		return !hasEquals && !hasValue
	default:
		return false
	}
}

func validateAutomationCollectionTrigger(trigger AutomationTrigger, conditions []AutomationCondition) error {
	if trigger.FieldID != "" || trigger.StatusID != "" || trigger.NodeID != "" || trigger.NodeIDs != nil ||
		trigger.WorkflowID != "" || trigger.Deadline != nil || trigger.Dwell != nil {
		return invalidAutomationDefinition("定时集合触发器使用工作项类型和条件筛选，不使用事件或工作流选择器")
	}
	schedule := trigger.Collection
	if schedule == nil {
		return invalidAutomationDefinition("定时集合须设置执行时间表")
	}
	filterCount := len(conditions) + len(schedule.Filters)
	if filterCount < 1 || filterCount > 20 {
		return invalidAutomationDefinition("定时集合触发器须设置 1 至 20 项筛选条件")
	}
	if err := ValidateAutomationCollectionFilters(schedule.Filters); err != nil {
		return err
	}
	return validateAutomationSchedule(AutomationSchedule{
		Frequency: schedule.Frequency, Every: schedule.Every, StartDate: schedule.StartDate, EndDate: schedule.EndDate,
		LocalTime: schedule.LocalTime, TimeZone: schedule.TimeZone, Weekday: schedule.Weekday, MonthDay: schedule.MonthDay,
	})
}

func validateAutomationSchedule(schedule AutomationSchedule) error {
	if schedule.Every < 1 || schedule.Every > 365 {
		return invalidAutomationDefinition("定时循环的执行间隔须为 1 至 365 个周期")
	}
	if schedule.StartDate == "" || !planningmodel.ValidScheduleDate(schedule.StartDate) ||
		(schedule.EndDate != "" && (!planningmodel.ValidScheduleDate(schedule.EndDate) || schedule.EndDate < schedule.StartDate)) {
		return invalidAutomationDefinition("请选择有效的开始日期及其后可选的结束日期")
	}
	if !validAutomationLocalTime(schedule.LocalTime) || !validAutomationTimeZone(schedule.TimeZone) {
		return invalidAutomationDefinition("请提供 24 小时制 HH:MM 的当地时间和有效的 IANA 时区或 UTC")
	}
	switch schedule.Frequency {
	case AutomationCollectionDay:
		if schedule.Weekday != 0 || schedule.MonthDay != 0 {
			return invalidAutomationDefinition("按日执行时不使用每周或每月的日期选项")
		}
	case AutomationCollectionWeek:
		if schedule.Weekday < 1 || schedule.Weekday > 7 || schedule.MonthDay != 0 {
			return invalidAutomationDefinition("按周执行时须选择星期一至星期日")
		}
	case AutomationCollectionMonth:
		if schedule.Weekday != 0 || (schedule.MonthDay != -1 && (schedule.MonthDay < 1 || schedule.MonthDay > 31)) {
			return invalidAutomationDefinition("按月执行时须选择 1 至 31 日或当月最后一天")
		}
	default:
		return invalidAutomationDefinition("请选择按日、按周或按月执行")
	}
	return nil
}

func validateAutomationNodeIDs(trigger AutomationTrigger) error {
	if !automationmodel.IsNodeDeadline(trigger) && !automationmodel.IsNodeDwell(trigger) {
		return invalidAutomationDefinition("只有节点计划日期和节点停留触发器可以选择多个节点")
	}
	if trigger.NodeID != "" || len(trigger.NodeIDs) < 1 || len(trigger.NodeIDs) > MaxProjectNodeFlowNodes {
		return invalidAutomationDefinition("节点列表须包含 1 至 50 个节点，且不能与单节点筛选同时配置")
	}
	seen := make(map[string]bool, len(trigger.NodeIDs))
	for _, id := range trigger.NodeIDs {
		if !configIdentifier.MatchString(id) || seen[id] {
			return invalidAutomationDefinition("节点列表须包含有效且不重复的节点标识")
		}
		seen[id] = true
	}
	return nil
}

func validateAutomationDwellTrigger(trigger AutomationTrigger) error {
	dwell := trigger.Dwell
	if dwell == nil || dwell.DurationMinutes < 1 || dwell.DurationMinutes > 525600 {
		return invalidAutomationDefinition("停留时长须为 1 至 525600 分钟")
	}
	if trigger.FieldID != "" || trigger.Deadline != nil {
		return invalidAutomationDefinition("停留时长触发器不使用日期来源或字段筛选")
	}
	switch dwell.Source {
	case AutomationDwellStatus:
		if !configIdentifier.MatchString(trigger.StatusID) || trigger.NodeID != "" ||
			(trigger.WorkflowID != "" && !configIdentifier.MatchString(trigger.WorkflowID)) {
			return invalidAutomationDefinition("状态停留触发器须选择有效状态，并可限定状态工作流")
		}
	case AutomationDwellNode:
		if !configIdentifier.MatchString(trigger.WorkflowID) || trigger.StatusID != "" ||
			(trigger.NodeID != "" && !configIdentifier.MatchString(trigger.NodeID)) {
			return invalidAutomationDefinition("节点停留触发器须选择有效节点工作流，并可限定节点")
		}
	default:
		return invalidAutomationDefinition("请选择状态或节点作为停留来源")
	}
	return nil
}

func validateAutomationDeadlineTrigger(trigger AutomationTrigger) error {
	deadline := trigger.Deadline
	if deadline == nil {
		return invalidAutomationDefinition("日期到达触发器须配置日期来源、当地时间和时区")
	}
	switch deadline.Source {
	case AutomationDeadlinePlannedDueDate:
		if trigger.FieldID != "" {
			return invalidAutomationDefinition("使用计划截止日期时无需选择日期字段")
		}
	case AutomationDeadlineDateField:
		if !configIdentifier.MatchString(trigger.FieldID) {
			return invalidAutomationDefinition("请选择有效的日期字段")
		}
	case AutomationDeadlineNodePlannedStart, AutomationDeadlineNodePlannedDue:
		if trigger.FieldID != "" {
			return invalidAutomationDefinition("使用节点计划日期时无需选择日期字段")
		}
		if !configIdentifier.MatchString(trigger.WorkflowID) ||
			(trigger.NodeID != "" && !configIdentifier.MatchString(trigger.NodeID)) {
			return invalidAutomationDefinition("请为节点计划日期选择有效的节点工作流和可选节点")
		}
	default:
		return invalidAutomationDefinition("请选择有效的日期来源")
	}
	if (deadline.Source == AutomationDeadlinePlannedDueDate || deadline.Source == AutomationDeadlineDateField) &&
		(trigger.WorkflowID != "" || trigger.NodeID != "") {
		return invalidAutomationDefinition("计划截止日期和日期字段触发器不使用工作流或节点筛选")
	}
	if deadline.OffsetDays < -365 || deadline.OffsetDays > 365 {
		return invalidAutomationDefinition("日期偏移须为 -365 至 365 个自然日")
	}
	if !validAutomationLocalTime(deadline.LocalTime) {
		return invalidAutomationDefinition("当地时间须使用 24 小时制 HH:MM 格式")
	}
	if !validAutomationTimeZone(deadline.TimeZone) {
		return invalidAutomationDefinition("请选择有效的 IANA 时区或 UTC")
	}
	if recurrence := deadline.Recurrence; recurrence != nil {
		if recurrence.EveryDays < 1 || recurrence.EveryDays > 365 {
			return invalidAutomationDefinition("重复间隔须为 1 至 365 个自然日")
		}
		if recurrence.StopWhen != nil && (len(recurrence.StopWhen) < 1 || len(recurrence.StopWhen) > MaxAutomationConditions) {
			return invalidAutomationDefinition("停止条件须包含 1 至 20 项比较")
		}
	}
	return nil
}

func validAutomationLocalTime(value string) bool {
	_, err := time.Parse("15:04", value)
	return len(value) == 5 && err == nil
}

func validAutomationTimeZone(name string) bool {
	if name == "" || name == "Local" || name == "posixrules" || len(name) > 128 ||
		strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

func validAutomationDate(value string) bool {
	_, relative := automationmodel.RelativeAutomationDate(value)
	return relative || planningmodel.ValidScheduleDate(value)
}

// automationDatesReversed compares two dates of the same form. A calendar date
// beside a relative one is checked when the rule runs.
func automationDatesReversed(start, due string) bool {
	if start == "" || due == "" {
		return false
	}
	startDays, startRelative := automationmodel.RelativeAutomationDate(start)
	dueDays, dueRelative := automationmodel.RelativeAutomationDate(due)
	if startRelative != dueRelative {
		return false
	}
	if startRelative {
		return startDays > dueDays
	}
	return start > due
}

func validateAutomationActionShape(trigger AutomationTrigger, action AutomationAction, expectedStatusID string, seenTransition bool, transitionWorkflowID string) error {
	if action.Kind == AutomationSetAssignees {
		return action.ValidateAssignees()
	}
	if action.Assignees != nil {
		return invalidAutomationDefinition("仅指派负责人动作可设置指派对象")
	}
	switch action.Kind {
	case AutomationSendNotification:
		if action.ChannelID != "" || action.StartDate != nil || action.DueDate != nil {
			return invalidAutomationDefinition("站内通知使用成员收件人")
		}
		return validateAutomationNotificationAction(trigger, action)
	case AutomationSendChannelMessage:
		if !validSystemUUID(action.ChannelID) || action.Recipients != nil || action.TypeID != "" || action.Title != "" ||
			action.Values != nil || action.StartDate != nil || action.DueDate != nil ||
			action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
			return invalidAutomationDefinition("外部通知动作只配置当前空间的渠道和通知模板")
		}
		return ValidateNotificationTemplate(action.NotificationTemplate, nil, false)
	case AutomationSetDates:
		if action.Recipients != nil || action.NotificationTemplate != nil || action.ChannelID != "" ||
			action.TypeID != "" || action.Title != "" || action.Values != nil ||
			action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
			return invalidAutomationDefinition("设置排期日期仅支持开始日期和截止日期")
		}
		if action.StartDate == nil && action.DueDate == nil {
			return invalidAutomationDefinition("设置排期日期须至少填写开始日期或截止日期")
		}
		if action.StartDate != nil && !validAutomationDate(*action.StartDate) {
			return invalidAutomationDefinition("开始日期须为空、有效的 YYYY-MM-DD 日期或 today、today+N、today-N（N 为 1 至 999 天）")
		}
		if action.DueDate != nil && !validAutomationDate(*action.DueDate) {
			return invalidAutomationDefinition("截止日期须为空、有效的 YYYY-MM-DD 日期或 today、today+N、today-N（N 为 1 至 999 天）")
		}
		if action.StartDate != nil && action.DueDate != nil && automationDatesReversed(*action.StartDate, *action.DueDate) {
			return invalidAutomationDefinition("截止日期不能早于开始日期")
		}
		return nil
	}
	if action.StartDate != nil || action.DueDate != nil {
		return invalidAutomationDefinition("开始日期和截止日期仅适用于设置排期日期动作")
	}
	if action.Recipients != nil || action.NotificationTemplate != nil || action.ChannelID != "" {
		return invalidAutomationDefinition("收件人、渠道和模板用于通知动作")
	}
	if action.Kind != AutomationTransitionStatus {
		if action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
			return invalidAutomationDefinition("流程、来源状态和目标状态适用于状态流转动作")
		}
		return nil
	}
	if (action.WorkflowID != "" && !configIdentifier.MatchString(action.WorkflowID)) ||
		!configIdentifier.MatchString(action.FromStatusID) || !configIdentifier.MatchString(action.ToStatusID) || action.FromStatusID == action.ToStatusID {
		return invalidAutomationDefinition("请选择有效的状态流程和两个不同的流转状态")
	}
	if action.TypeID != "" || action.Title != "" || action.Values != nil {
		return invalidAutomationDefinition("状态流转动作使用触发工作项，无需填写类型、标题或字段值")
	}
	if trigger.EventType == "work_item.node_completed" || trigger.EventType == "work_item.node_activated" ||
		automationmodel.IsNodeDeadline(trigger) || automationmodel.IsNodeDwell(trigger) {
		return invalidAutomationDefinition("状态流转动作须使用适用于状态流程工作项的触发条件")
	}
	if trigger.WorkflowID != "" && trigger.WorkflowID != action.WorkflowID {
		return invalidAutomationDefinition("触发工作流须与状态流转动作的工作流一致")
	}
	if seenTransition && transitionWorkflowID != action.WorkflowID {
		return invalidAutomationDefinition("同一规则内的状态流转步骤须属于同一状态工作流")
	}
	if expectedStatusID != "" && expectedStatusID != action.FromStatusID {
		return invalidAutomationDefinition("触发状态须与状态流转动作的来源状态一致")
	}
	if !seenTransition && trigger.Collection != nil && !automationCollectionCanMatchStatusTransition(trigger.Collection.Filters, action) {
		return invalidAutomationDefinition("定时集合筛选须允许状态流转动作的来源状态和工作流")
	}
	return nil
}

func automationCollectionCanMatchStatusTransition(filters []AutomationCollectionFilter, action AutomationAction) bool {
	for _, filter := range filters {
		switch filter.Kind {
		case AutomationCollectionFilterActiveNode, AutomationCollectionFilterWorkflowNode:
			return false
		case AutomationCollectionFilterDateWindow:
			switch filter.Source {
			case AutomationCollectionDateNodePlannedStart, AutomationCollectionDateNodePlannedDue, AutomationCollectionDateNodeCompleted:
				return false
			}
		case AutomationCollectionFilterStatus:
			includesSource := slices.Contains(filter.StatusIDs, action.FromStatusID)
			if filter.WorkflowID != action.WorkflowID || (filter.Operator == "in" && !includesSource) || (filter.Operator == "not_in" && includesSource) {
				return false
			}
		}
	}
	return true
}

func validateAutomationNotificationAction(trigger AutomationTrigger, action AutomationAction) error {
	if action.TypeID != "" || action.Title != "" || action.Values != nil ||
		action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
		return invalidAutomationDefinition("发送通知动作仅填写收件人和通知模板")
	}
	if err := ValidateNotificationTemplate(action.NotificationTemplate, nil, false); err != nil {
		return err
	}
	return ValidateAutomationNotificationRecipients(trigger, action.Recipients)
}

func ValidateAutomationNotificationRecipients(trigger AutomationTrigger, recipients []AutomationNotificationRecipient) error {
	if len(recipients) < 1 || len(recipients) > 8 {
		return invalidAutomationDefinition("请选择 1 至 8 种通知收件人")
	}
	seen := make(map[string]bool, len(recipients))
	for _, selector := range recipients {
		if seen[selector.Kind] {
			return invalidAutomationDefinition("通知收件人类别不能重复")
		}
		seen[selector.Kind] = true
		if err := validateAutomationNotificationRecipient(trigger, selector); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationNotificationRecipient(trigger AutomationTrigger, selector AutomationNotificationRecipient) error {
	if selector.AddedOnly && (selector.Kind != AutomationNotificationRecordAssignees || trigger.EventType != RecordAssigneesChangedEvent) {
		return invalidAutomationDefinition("仅通知新增负责人须使用工作项负责人变更触发器")
	}
	switch selector.Kind {
	case AutomationNotificationMembers:
		if selector.RoleIDs == nil && len(selector.MemberIDs) > 0 && validDefinitionIDs(selector.MemberIDs, 50) {
			return nil
		}
		return invalidAutomationDefinition("指定成员须填写 1 至 50 个不同的成员标识")
	case AutomationNotificationRoles:
		if selector.MemberIDs == nil && len(selector.RoleIDs) > 0 && validDefinitionIDs(selector.RoleIDs, 50) {
			return nil
		}
		return invalidAutomationDefinition("指定角色须填写 1 至 50 个不同的角色标识")
	}
	if selector.MemberIDs != nil || selector.RoleIDs != nil {
		return invalidAutomationDefinition("只有指定成员和角色可以填写相应的标识")
	}
	switch selector.Kind {
	case AutomationNotificationTriggerNodeAssignees:
		return validateAutomationNotificationNodeTrigger(trigger)
	case AutomationNotificationTriggerActor:
		if trigger.EventType == "work_item.created" || automationmodel.IsScheduledTrigger(trigger) {
			return invalidAutomationDefinition("创建工作项和定时触发器不能通知规则触发人")
		}
	case AutomationNotificationRecordAssignees, AutomationNotificationActiveNodeAssignees,
		AutomationNotificationFollowers, AutomationNotificationCreator:
	default:
		return invalidAutomationDefinition("请选择支持的通知收件人类别")
	}
	return nil
}

func validateAutomationNotificationNodeTrigger(trigger AutomationTrigger) error {
	if trigger.EventType != "work_item.node_completed" && trigger.EventType != "work_item.node_activated" &&
		!automationmodel.IsNodeDeadline(trigger) && !automationmodel.IsNodeDwell(trigger) {
		return invalidAutomationDefinition("通知触发节点负责人须使用节点计划日期、节点停留、节点开始或节点完成触发器")
	}
	if !configIdentifier.MatchString(trigger.WorkflowID) ||
		(trigger.NodeID != "" && !configIdentifier.MatchString(trigger.NodeID)) ||
		(trigger.EventType != "work_item.node_activated" && trigger.NodeID == "" && len(trigger.NodeIDs) == 0) {
		return invalidAutomationDefinition("通知节点负责人须明确选择工作流和节点")
	}
	return nil
}

func ValidateAutomationNotificationNodeWorkflow(definition *ProjectDefinition, trigger AutomationTrigger) error {
	if definition == nil {
		return invalidAutomationNotificationNode()
	}
	index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == trigger.WorkflowID })
	if index < 0 || definition.Workflows[index].NodeFlow == nil {
		return invalidAutomationNotificationNode()
	}
	flow := definition.Workflows[index].NodeFlow
	selected := trigger.NodeIDs
	if trigger.NodeID != "" {
		selected = []string{trigger.NodeID}
	}
	for _, id := range selected {
		if _, ok := AutomationNotificationNode(flow, id); !ok {
			return invalidAutomationNotificationNode()
		}
	}
	if len(selected) == 0 && !slices.ContainsFunc(flow.Nodes, func(node ProjectWorkflowNode) bool {
		return notificationNodeSupported(node)
	}) {
		return invalidAutomationNotificationNode()
	}
	return nil
}

func invalidAutomationNotificationNode() error {
	return invalidAutomationDefinition("通知节点负责人仅支持当前工作流中未受限的人工节点")
}

func AutomationNotificationNode(flow *ProjectNodeFlow, nodeID string) (ProjectWorkflowNode, bool) {
	index := slices.IndexFunc(flow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if index < 0 {
		return ProjectWorkflowNode{}, false
	}
	node := flow.Nodes[index]
	return node, notificationNodeSupported(node)
}

func notificationNodeSupported(node ProjectWorkflowNode) bool {
	return !node.Restricted && (node.Completion == "any" || node.Completion == "all")
}

func ValidateAutomationNotificationRoleReferences(definition *ProjectDefinition, typeID string, action AutomationAction) error {
	for _, selector := range action.Recipients {
		if selector.Kind != AutomationNotificationRoles {
			continue
		}
		if definition != nil {
			kind, err := workitemmodel.ConfiguredProjectType(*definition, typeID)
			if err == nil && !slices.ContainsFunc(selector.RoleIDs, func(id string) bool { return !slices.Contains(kind.RoleIDs, id) }) {
				continue
			}
		}
		return invalidAutomationDefinition("通知收件人须引用触发工作项类型的角色")
	}
	return nil
}

func ValidateAutomationReferences(kinds map[string]Type, definition *ProjectDefinition,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	return ValidateAutomationRuleReferences(kinds, definition, trigger, "", conditions, []AutomationAction{action})
}

func ValidateAutomationRuleReferences(kinds map[string]Type, definition *ProjectDefinition,
	trigger AutomationTrigger, conditionMatch string, conditions []AutomationCondition, actions []AutomationAction) error {
	if err := ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, definition, trigger, conditionMatch, conditions, actions, true); err != nil {
		return err
	}
	earlierSetValues := make(map[string]json.RawMessage)
	for _, action := range actions {
		switch action.Kind {
		case "set_fields":
			for id, value := range action.Values {
				workitemmodel.ApplyRecordValue(earlierSetValues, id, value)
			}
		case AutomationTransitionStatus:
			if err := validateAutomationStatusTransition(kinds[trigger.TypeID], definition, action, earlierSetValues); err != nil {
				return err
			}
		}
	}
	return nil
}

func ValidateAutomationReferencesWithWorkflowCheck(kinds map[string]Type, definition *ProjectDefinition,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction, checkWorkflow bool) error {
	return ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, definition, trigger, "", conditions, []AutomationAction{action}, checkWorkflow)
}

func ValidateAutomationRuleReferencesWithWorkflowCheck(kinds map[string]Type, definition *ProjectDefinition,
	trigger AutomationTrigger, conditionMatch string, conditions []AutomationCondition, actions []AutomationAction, checkWorkflow bool) error {
	if err := ValidateAutomationRuleShape(trigger, conditionMatch, conditions, actions); err != nil {
		return err
	}
	if trigger.EventType == AutomationRecurringScheduledEvent {
		return nil
	}
	source := kinds[trigger.TypeID]
	if source.ID == "" || source.Visibility == ParticipantsRecordVisibility || len(source.ReadGroupIDs) != 0 {
		return invalidAutomationDefinition("触发工作项类型须存在并对项目公开")
	}
	if checkWorkflow {
		var err error
		if trigger.EventType == AutomationDwellEventType && trigger.Dwell != nil && trigger.Dwell.Source == AutomationDwellStatus {
			err = validateAutomationDwellStatus(definition, source, trigger)
		} else {
			err = validateAutomationWorkflowTrigger(definition, source, trigger)
		}
		if err != nil {
			return err
		}
	}
	sourceFields := indexBy(source.Fields, func(field Field) string { return field.ID })
	if trigger.FieldID != "" {
		field := sourceFields[trigger.FieldID]
		if !automationFieldReadable(field) {
			return invalidAutomationDefinition("触发字段须对项目公开可读")
		}
		if trigger.EventType == AutomationDeadlineEventType && field.Kind != "date" {
			return invalidAutomationDefinition("日期到达触发器须使用实际存储的日期字段")
		}
		if field.Kind == FormulaFieldKind {
			return invalidAutomationDefinition("公式字段不会产生字段变更事件，请选择实际写入的字段作为触发条件")
		}
	}
	if !validAutomationConditionReferences(kinds, source, sourceFields, definition, conditions, checkWorkflow) {
		return invalidAutomationDefinition("条件须比较公开可读的受支持字段或内置属性，并提供有效的比较值")
	}
	if trigger.Collection != nil {
		if err := ValidateAutomationCollectionFilterReferences(trigger.Collection.Filters, source, sourceFields, definition, checkWorkflow); err != nil {
			return err
		}
	}
	if deadline := trigger.Deadline; deadline != nil && deadline.Recurrence != nil {
		if err := validateAutomationRecurrenceConditionsWithContext(kinds, source, definition, deadline.Recurrence.StopWhen, checkWorkflow); err != nil {
			return err
		}
	}

	for _, action := range actions {
		target := kinds[automationActionTarget(trigger, action)]
		switch action.Kind {
		case "set_fields":
			if action.TypeID != "" || action.Title != "" || len(action.Values) == 0 {
				return invalidAutomationDefinition("设置字段须填写当前工作项的目标字段及值")
			}
		case AutomationSetDates:
			continue
		case AutomationSetAssignees:
			if action.Assignees.Kind == "role" {
				if definition == nil {
					return invalidAutomationDefinition("指派负责人须引用触发工作项类型的角色")
				}
				kind, err := workitemmodel.ConfiguredProjectType(*definition, source.ID)
				if err != nil || !slices.Contains(kind.RoleIDs, action.Assignees.RoleID) {
					return invalidAutomationDefinition("指派负责人须引用触发工作项类型的角色")
				}
			}
			continue
		case "create_record":
			if target.ID == "" || target.Visibility == ParticipantsRecordVisibility || len(target.ReadGroupIDs) != 0 {
				return invalidAutomationDefinition("创建工作项的类型须存在并对项目公开")
			}
			if _, err := normalizeRecordTitle(action.Title); err != nil {
				return invalidAutomationDefinition("创建工作项须填写有效的标题")
			}
		case AutomationSendNotification:
			if err := ValidateNotificationTemplate(action.NotificationTemplate, source.Fields, true); err != nil {
				return err
			}
			if err := ValidateAutomationNotificationRoleReferences(definition, source.ID, action); err != nil {
				return err
			}
			if checkWorkflow && action.IncludesRecipient(AutomationNotificationTriggerNodeAssignees) {
				if err := ValidateAutomationNotificationNodeWorkflow(definition, trigger); err != nil {
					return err
				}
			}
			continue
		case AutomationSendChannelMessage:
			if err := ValidateNotificationTemplate(action.NotificationTemplate, source.Fields, true); err != nil {
				return err
			}
			continue
		case AutomationTransitionStatus:
			continue
		default:
			return invalidAutomationDefinition("请选择设置字段、设置排期日期、指派负责人、创建工作项、状态流转或通知动作")
		}
		targetFields := indexBy(target.Fields, func(field Field) string { return field.ID })
		for id, value := range action.Values {
			field := targetFields[id]
			if FieldValueReferencesMembers(field, value) {
				return invalidAutomationDefinition("自动化动作不能写入人员字段")
			}
			if field.Kind == AttachmentFieldKind {
				return invalidAutomationDefinition("自动化动作不能写入附件字段")
			}
			if !automationFieldReadable(field) || len(field.WriteRoleIDs) != 0 || len(field.WriteGroupIDs) != 0 || validateRecordField(field, value) != nil {
				return invalidAutomationDefinition("动作字段须对项目公开读写，且提供有效值")
			}
			if err := workitemmodel.ValidateFieldValueOptionAvailability(field, nil, value); err != nil {
				return err
			}
		}
		if action.Kind == "create_record" {
			if err := ValidateAutomationCreation(definition, target, action.Values); err != nil {
				return err
			}
		}
	}
	return nil
}

func ValidateAutomationRecurrenceConditions(kinds map[string]Type, source Type, stopWhen []AutomationCondition) error {
	return validateAutomationRecurrenceConditionsWithContext(kinds, source, nil, stopWhen, false)
}

func validateAutomationRecurrenceConditionsWithContext(kinds map[string]Type, source Type, definition *ProjectDefinition, stopWhen []AutomationCondition, checkWorkflow bool) error {
	if len(stopWhen) != 0 && !validAutomationConditionReferences(kinds, source, indexBy(source.Fields, func(field Field) string { return field.ID }), definition, stopWhen, checkWorkflow) {
		return invalidAutomationDefinition("停止条件须比较公开可读的受支持字段或内置属性，并提供有效的比较值")
	}
	return nil
}

func automationAllowedStatusIDs(source Type, definition *ProjectDefinition) map[string]bool {
	allowed := make(map[string]bool)
	if definition != nil {
		if kind, err := workitemmodel.ConfiguredProjectType(*definition, source.ID); err == nil && len(kind.WorkflowIDs) > 0 {
			for _, workflow := range definition.Workflows {
				if slices.Contains(kind.WorkflowIDs, workflow.ID) {
					for _, status := range workflow.Statuses {
						allowed[status.ID] = true
					}
				}
			}
			return allowed
		}
	}
	workflow := source.Workflow
	if workflow == nil {
		workflow = DefaultWorkflow()
	}
	for _, status := range workflow.Statuses {
		allowed[status.ID] = true
	}
	return allowed
}

func validAutomationConditionReferences(kinds map[string]Type, source Type, fields map[string]Field, definition *ProjectDefinition, conditions []AutomationCondition, checkWorkflow bool) bool {
	var allowedStatuses map[string]bool
	for _, condition := range conditions {
		if !validAutomationConditionShape(condition) {
			return false
		}
		op := condition.EffectiveOperator()
		operand := condition.EffectiveOperand()
		if condition.Property != "" {
			if !validAutomationPropertyCondition(condition.Property, op, operand, kinds, source, definition, checkWorkflow, &allowedStatuses) {
				return false
			}
			continue
		}
		field := fields[condition.FieldID]
		if !automationFieldReadable(field) || field.Kind == FormulaFieldKind {
			return false
		}
		if !validAutomationFieldCondition(field, op, operand) {
			return false
		}
	}
	return true
}

func validAutomationPropertyCondition(property, op string, operand json.RawMessage, kinds map[string]Type, source Type,
	definition *ProjectDefinition, checkWorkflow bool, allowedStatuses *map[string]bool,
) bool {
	switch property {
	case automationmodel.ConditionPropertyStatus:
		switch op {
		case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
			return true
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals:
			var id string
			if json.Unmarshal(operand, &id) != nil || !configIdentifier.MatchString(id) {
				return false
			}
			if !checkWorkflow {
				return true
			}
			if *allowedStatuses == nil {
				*allowedStatuses = automationAllowedStatusIDs(source, definition)
			}
			return (*allowedStatuses)[id]
		case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			var ids []string
			if json.Unmarshal(operand, &ids) != nil || len(ids) == 0 || !validDefinitionIDs(ids, MaxAutomationConditionListItems) {
				return false
			}
			if !checkWorkflow {
				return true
			}
			if *allowedStatuses == nil {
				*allowedStatuses = automationAllowedStatusIDs(source, definition)
			}
			for _, id := range ids {
				if !(*allowedStatuses)[id] {
					return false
				}
			}
			return true
		default:
			return false
		}
	case automationmodel.ConditionPropertyType:
		validType := func(id string) bool {
			if !configIdentifier.MatchString(id) {
				return false
			}
			if kinds == nil {
				return true
			}
			kind := kinds[id]
			return kind.ID != "" && kind.Visibility != ParticipantsRecordVisibility && len(kind.ReadGroupIDs) == 0
		}
		switch op {
		case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
			return true
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals:
			var id string
			return json.Unmarshal(operand, &id) == nil && validType(id)
		case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			var ids []string
			if json.Unmarshal(operand, &ids) != nil || len(ids) == 0 || !validDefinitionIDs(ids, MaxAutomationConditionListItems) {
				return false
			}
			for _, id := range ids {
				if !validType(id) {
					return false
				}
			}
			return true
		default:
			return false
		}
	case automationmodel.ConditionPropertyAssignee:
		switch op {
		case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
			return true
		case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			var ids []string
			return json.Unmarshal(operand, &ids) == nil && len(ids) > 0 && len(ids) <= MaxAutomationConditionListItems &&
				workitemmodel.ValidateSnapshotFieldValue(Field{Kind: "multi_member"}, operand) == nil
		default:
			return false
		}
	case automationmodel.ConditionPropertyDueDate:
		switch op {
		case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
			return true
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals,
			automationmodel.ConditionOperatorGreater, automationmodel.ConditionOperatorLess:
			return !workitemmodel.RecordValueCleared(operand) &&
				workitemmodel.ValidateSnapshotFieldValue(Field{Kind: "date"}, operand) == nil
		default:
			return false
		}
	default:
		return false
	}
}

func validAutomationConditionTextOperand(operand json.RawMessage) bool {
	var text string
	return json.Unmarshal(operand, &text) == nil && utf8.RuneCountInString(text) <= MaxAutomationConditionTextRunes
}

func validAutomationFieldCondition(field Field, op string, operand json.RawMessage) bool {
	switch op {
	case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
		return field.Kind != "" && field.Kind != FormulaFieldKind
	case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals:
		if !automationConditionFieldKind(field.Kind) && field.Kind != "member" {
			return false
		}
		if (field.Kind == "text" || field.Kind == "rich_text" || field.Kind == "url") && !validAutomationConditionTextOperand(operand) {
			return false
		}
		return !workitemmodel.RecordValueCleared(operand) && workitemmodel.ValidateSnapshotFieldValue(field, operand) == nil
	case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
		switch field.Kind {
		case "select", "multi_select":
			var ids []string
			return json.Unmarshal(operand, &ids) == nil && len(ids) > 0 && len(ids) <= MaxAutomationConditionListItems &&
				workitemmodel.ValidateSnapshotFieldValue(Field{Kind: "multi_select", Options: field.Options}, operand) == nil
		case "member", "multi_member":
			var ids []string
			return json.Unmarshal(operand, &ids) == nil && len(ids) > 0 && len(ids) <= MaxAutomationConditionListItems &&
				workitemmodel.ValidateSnapshotFieldValue(Field{Kind: "multi_member"}, operand) == nil
		case "tags":
			tags, err := workitemmodel.ParseTagList(operand)
			return err == nil && len(tags) > 0 && len(tags) <= 20
		default:
			return false
		}
	case automationmodel.ConditionOperatorGreater, automationmodel.ConditionOperatorLess:
		switch field.Kind {
		case "number", "percentage", "date":
			return !workitemmodel.RecordValueCleared(operand) && workitemmodel.ValidateSnapshotFieldValue(field, operand) == nil
		default:
			return false
		}
	case automationmodel.ConditionOperatorContains:
		switch field.Kind {
		case "text", "url":
			var text string
			return json.Unmarshal(operand, &text) == nil && text != "" &&
				utf8.RuneCountInString(text) <= MaxAutomationConditionTextRunes &&
				workitemmodel.ValidateSnapshotFieldValue(Field{Kind: "text"}, operand) == nil
		case "rich_text":
			var text string
			return json.Unmarshal(operand, &text) == nil && text != "" &&
				utf8.RuneCountInString(text) <= MaxAutomationConditionTextRunes &&
				workitemmodel.ValidateSnapshotFieldValue(Field{Kind: "rich_text"}, operand) == nil
		default:
			return false
		}
	default:
		return false
	}
}

func validateAutomationDwellStatus(definition *ProjectDefinition, source Type, trigger AutomationTrigger) error {
	var workflowIDs []string
	if definition != nil {
		kind, err := workitemmodel.ConfiguredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	isNonterminal := func(statuses []WorkflowStatus) bool {
		category := workitemmodel.WorkflowStatusCategory(statuses, trigger.StatusID)
		return category == "todo" || category == "in_progress"
	}
	if len(workflowIDs) == 0 && trigger.WorkflowID == "" && source.Workflow != nil && isNonterminal(source.Workflow.Statuses) {
		return nil
	}
	if len(workflowIDs) > 0 {
		for _, workflow := range definition.Workflows {
			if workflow.NodeFlow == nil && slices.Contains(workflowIDs, workflow.ID) &&
				(trigger.WorkflowID == "" || workflow.ID == trigger.WorkflowID) && isNonterminal(workflow.Statuses) {
				return nil
			}
		}
	}
	return invalidAutomationDefinition("请选择该工作项类型状态工作流中的未完成状态")
}

func validateAutomationWorkflowTrigger(definition *ProjectDefinition, source Type, trigger AutomationTrigger) error {
	if trigger.StatusID == "" && trigger.NodeID == "" && trigger.NodeIDs == nil && trigger.WorkflowID == "" {
		return nil
	}
	var workflowIDs []string
	if definition != nil {
		kind, err := workitemmodel.ConfiguredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	if len(workflowIDs) == 0 && trigger.StatusID != "" && WorkflowHasStatus(source.Workflow, trigger.StatusID) {
		return nil
	}
	if len(workflowIDs) > 0 {
		for _, workflow := range definition.Workflows {
			if !slices.Contains(workflowIDs, workflow.ID) || (trigger.WorkflowID != "" && workflow.ID != trigger.WorkflowID) {
				continue
			}
			if trigger.StatusID != "" && slices.ContainsFunc(workflow.Statuses, func(status WorkflowStatus) bool { return status.ID == trigger.StatusID }) {
				return nil
			}
			if trigger.StatusID == "" && workflow.NodeFlow != nil && automationWorkflowContainsTriggerNodes(workflow.NodeFlow, trigger) {
				return nil
			}
		}
	}
	return invalidAutomationDefinition("触发配置须引用工作项类型可用的状态、节点或节点流")
}

func automationWorkflowContainsTriggerNodes(flow *ProjectNodeFlow, trigger AutomationTrigger) bool {
	containsNode := func(id string) bool {
		return slices.ContainsFunc(flow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == id })
	}
	if trigger.NodeID != "" {
		return containsNode(trigger.NodeID)
	}
	for _, id := range trigger.NodeIDs {
		if !containsNode(id) {
			return false
		}
	}
	return true
}

func automationFieldReadable(field Field) bool {
	return field.ID != "" && len(field.ReadRoleIDs) == 0 && len(field.ReadGroupIDs) == 0
}

func automationConditionFieldKind(kind string) bool {
	switch kind {
	case "text", "rich_text", "number", "boolean", "select", "date", "percentage", "url":
		return true
	default:
		return false
	}
}

func validateAutomationStatusTransition(source Type, definition *ProjectDefinition, action AutomationAction, earlierSetValues map[string]json.RawMessage) error {
	invalidEdge := func() error {
		return invalidAutomationDefinition("请选择触发工作项类型的状态流程和允许直接流转的状态，流转须省略角色要求和必填表单内容")
	}
	var workflowIDs []string
	if definition != nil {
		kind, err := workitemmodel.ConfiguredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	if action.WorkflowID == "" {
		if len(workflowIDs) != 0 {
			return invalidEdge()
		}
		workflow := source.Workflow
		if workflow == nil {
			workflow = DefaultWorkflow()
		}
		if slices.Contains(workflow.Transitions, WorkflowTransition{From: action.FromStatusID, To: action.ToStatusID}) {
			return nil
		}
		return invalidEdge()
	}
	if !slices.Contains(workflowIDs, action.WorkflowID) {
		return invalidEdge()
	}
	index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == action.WorkflowID })
	if index < 0 || definition.Workflows[index].NodeFlow != nil {
		return invalidEdge()
	}
	workflow := definition.Workflows[index]
	for _, edge := range workflow.Transitions {
		if edge.From != action.FromStatusID || edge.To != action.ToStatusID || len(edge.RoleIDs) != 0 {
			continue
		}
		if edge.FormID == "" {
			return nil
		}
		form := DefinitionRecordForm(*definition, edge.FormID)
		if form != nil && form.Context == "transition" && form.TypeID == source.ID && len(form.RequiredRoleIDs) == 0 &&
			automationTransitionFormSatisfied(source, *form, earlierSetValues) {
			return nil
		}
	}
	return invalidEdge()
}

func automationTransitionFormSatisfied(source Type, form ProjectForm, earlierSetValues map[string]json.RawMessage) bool {
	sourceFields := indexBy(source.Fields, func(field Field) string { return field.ID })
	for _, field := range form.Fields {
		if !field.Required && field.RequiredWhen == nil {
			continue
		}
		if len(earlierSetValues) == 0 {
			return false
		}
		value, present := earlierSetValues[field.FieldID]
		// Mark Required so blank text or empty lists fail just as they do on transition execution.
		targetField := sourceFields[field.FieldID]
		targetField.Required = true
		if !present || !workitemmodel.RecordFormHasRequiredValue(targetField, value) {
			return false
		}
	}
	return true
}

func AutomationConditionsNeedWorkflow(conditions []AutomationCondition) bool {
	return slices.ContainsFunc(conditions, func(condition AutomationCondition) bool {
		return condition.Property == automationmodel.ConditionPropertyStatus
	})
}

func AutomationActionsNeedDefinition(actions []AutomationAction, executing bool) bool {
	return slices.ContainsFunc(actions, func(action AutomationAction) bool {
		return action.Kind == "create_record" ||
			(!executing && action.Kind == AutomationTransitionStatus) ||
			(action.Kind == AutomationSetAssignees && action.Assignees != nil && action.Assignees.Kind == "role") ||
			(action.Kind == AutomationSendNotification && action.IncludesRecipient(AutomationNotificationRoles))
	})
}

func AutomationActionsIncludeTriggerNodeRecipients(actions []AutomationAction) bool {
	return slices.ContainsFunc(actions, func(action AutomationAction) bool {
		return action.Kind == AutomationSendNotification && action.IncludesRecipient(AutomationNotificationTriggerNodeAssignees)
	})
}

func ValidateAutomationCreation(definition *ProjectDefinition, target Type, values map[string]json.RawMessage) error {
	if definition == nil {
		for _, field := range target.Fields {
			if field.Required && !workitemmodel.RecordFormHasRequiredValue(field, values[field.ID]) {
				return invalidAutomationDefinition("创建动作须提供工作项类型的必填字段")
			}
		}
		return nil
	}
	config := *definition
	kind, err := workitemmodel.ConfiguredProjectType(config, target.ID)
	if err != nil {
		return err
	}
	resolved, err := workitemmodel.RecordDefaults(values, config, kind)
	if err == nil {
		err = ValidateCreateFormFields(config, kind, resolved)
	}
	if err != nil {
		if errs.HasCode(err, "field_option_disabled") || errs.HasCode(err, "field_option_has_children") {
			return err
		}
		return invalidAutomationDefinition("创建动作须提供工作项类型及创建表单的必填字段")
	}
	if GeneratedRecordNeedsBusinessLine(kind.BusinessLineForm, resolved, nil) {
		return invalidAutomationDefinition("自动创建的工作项须配置可用的业务线默认规则")
	}
	key := GeneratedBusinessLineRoutingKey(kind)
	inactiveRoleIDs, err := workitemmodel.EffectiveInactiveRecordRoleIDs(kind, nil, key, resolved)
	if err != nil {
		return err
	}
	if err := ValidateCreateFormRoles(config, kind, nil, inactiveRoleIDs...); err != nil {
		return invalidAutomationDefinition("创建动作不能使用要求指派流程角色的工作项类型")
	}
	if key != "" {
		flow := SelectRecordCreationWorkflowForBusinessLine(kind, "", resolved, key)
		if HasRequiredCrossSpaceField(kind, flow) {
			return invalidAutomationDefinition("业务线默认选择的工作流含须手动填写的跨空间关联字段")
		}
	}
	return nil
}
