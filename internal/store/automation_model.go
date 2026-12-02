package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	automationDeadlineEventType        = "work_item.date_reached"
	automationDeadlinePlannedDueDate   = "planned_due_date"
	automationDeadlineDateField        = "date_field"
	automationDeadlineNodePlannedStart = "node_planned_start"
	automationDeadlineNodePlannedDue   = "node_planned_due"
	automationDwellEventType           = "work_item.dwell_elapsed"
	automationDwellStatus              = "status"
	automationDwellNode                = "node"
	automationCollectionEventType      = "automation.collection_scheduled"
	automationRecurringScheduledEvent  = "automation.recurring_scheduled"
	automationCollectionDay            = "day"
	automationCollectionWeek           = "week"
	automationCollectionMonth          = "month"
	automationTransitionStatus         = "transition_status"
	automationSendChannelMessage       = "send_channel_message"
	automationSendMetricDigest         = "send_metric_digest"
)

type AutomationTrigger struct {
	EventType       string                        `json:"eventType"`
	TypeID          string                        `json:"typeId,omitempty"`
	FieldID         string                        `json:"fieldId,omitempty"`
	StatusID        string                        `json:"statusId,omitempty"`
	NodeID          string                        `json:"nodeId,omitempty"`
	NodeIDs         []string                      `json:"nodeIds,omitempty"`
	WorkflowID      string                        `json:"workflowId,omitempty"`
	IncludeImported bool                          `json:"includeImported,omitempty"`
	Deadline        *AutomationDeadline           `json:"deadline,omitempty"`
	Dwell           *AutomationDwell              `json:"dwell,omitempty"`
	Collection      *AutomationCollectionSchedule `json:"collection,omitempty"`
	Schedule        *AutomationSchedule           `json:"schedule,omitempty"`
}

type AutomationDeadline struct {
	Source     string                        `json:"source"`
	OffsetDays int                           `json:"offsetDays"`
	LocalTime  string                        `json:"localTime"`
	TimeZone   string                        `json:"timeZone"`
	Recurrence *AutomationDeadlineRecurrence `json:"recurrence,omitempty"`
}

type AutomationDeadlineRecurrence struct {
	EveryDays int                   `json:"everyDays"`
	StopWhen  []AutomationCondition `json:"stopWhen,omitempty"`
}

type AutomationDwell struct {
	Source          string `json:"source"`
	DurationMinutes int    `json:"durationMinutes"`
}

type AutomationCollectionSchedule struct {
	Frequency string                       `json:"frequency"`
	Every     int                          `json:"every"`
	StartDate string                       `json:"startDate"`
	EndDate   string                       `json:"endDate,omitempty"`
	LocalTime string                       `json:"localTime"`
	TimeZone  string                       `json:"timeZone"`
	Weekday   int                          `json:"weekday,omitempty"`
	MonthDay  int                          `json:"monthDay,omitempty"`
	Filters   []AutomationCollectionFilter `json:"filters,omitempty"`
}

type AutomationSchedule struct {
	Frequency string `json:"frequency"`
	Every     int    `json:"every"`
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate,omitempty"`
	LocalTime string `json:"localTime"`
	TimeZone  string `json:"timeZone"`
	Weekday   int    `json:"weekday,omitempty"`
	MonthDay  int    `json:"monthDay,omitempty"`
}

func isAutomationScheduledTrigger(trigger AutomationTrigger) bool {
	return trigger.EventType == automationDeadlineEventType || trigger.EventType == automationDwellEventType ||
		trigger.EventType == automationCollectionEventType || trigger.EventType == automationRecurringScheduledEvent
}

func (trigger *AutomationTrigger) normalizeSelectors() {
	trigger.NodeIDs = slices.Clone(trigger.NodeIDs)
	slices.Sort(trigger.NodeIDs)
	if trigger.Collection != nil && len(trigger.Collection.Filters) > 0 {
		collection := *trigger.Collection
		collection.Filters = cloneAutomationCollectionFilters(collection.Filters)
		for i := range collection.Filters {
			filter := &collection.Filters[i]
			slices.Sort(filter.NodeIDs)
			slices.Sort(filter.StatusIDs)
			slices.Sort(filter.Categories)
		}
		trigger.Collection = &collection
	}
}

type AutomationCondition struct {
	FieldID string          `json:"fieldId"`
	Equals  json.RawMessage `json:"equals"`
}

type AutomationAction struct {
	Kind                 string                            `json:"kind"`
	TypeID               string                            `json:"typeId,omitempty"`
	Title                string                            `json:"title,omitempty"`
	Values               map[string]json.RawMessage        `json:"values,omitempty"`
	WorkflowID           string                            `json:"workflowId,omitempty"`
	FromStatusID         string                            `json:"fromStatusId,omitempty"`
	ToStatusID           string                            `json:"toStatusId,omitempty"`
	Recipients           []AutomationNotificationRecipient `json:"recipients,omitempty"`
	NotificationTemplate *NotificationTemplate             `json:"notificationTemplate,omitempty"`
	ChannelID            string                            `json:"channelId,omitempty"`
	Charts               []MetricChartRef                  `json:"charts,omitempty"`
	MemberIDs            []string                          `json:"memberIds,omitempty"`
}

func (action *AutomationAction) normalize() {
	switch action.Kind {
	case "create_record":
		action.Title = strings.TrimSpace(action.Title)
	case automationSendNotification, automationSendChannelMessage:
		action.NotificationTemplate = action.NotificationTemplate.normalized()
	case automationSendMetricDigest:
		action.MemberIDs = slices.Clone(action.MemberIDs)
		slices.Sort(action.MemberIDs)
	}
}

type AutomationRuleInput struct {
	ExpectedRevision int64                 `json:"expectedRevision"`
	Name             string                `json:"name"`
	InstallationID   string                `json:"installationId"`
	Enabled          bool                  `json:"enabled"`
	Trigger          AutomationTrigger     `json:"trigger"`
	Conditions       []AutomationCondition `json:"conditions,omitempty"`
	Action           AutomationAction      `json:"action"`
}

type AutomationRule struct {
	ID             string                `json:"id"`
	ProjectID      string                `json:"projectId"`
	Revision       int64                 `json:"revision"`
	Name           string                `json:"name"`
	InstallationID string                `json:"installationId"`
	Enabled        bool                  `json:"enabled"`
	Trigger        AutomationTrigger     `json:"trigger"`
	Conditions     []AutomationCondition `json:"conditions"`
	Action         AutomationAction      `json:"action"`
	UpdatedAt      time.Time             `json:"updatedAt"`
}

type automationRuleRevision struct {
	AutomationRule
	TenantID              string
	AuthorizationID       int64
	StartPosition         int64
	RecurrenceGeneration  sql.NullInt64 `json:"-"`
	RecurrenceStartedAt   sql.NullTime  `json:"-"`
	RecurrenceActiveSince sql.NullTime  `json:"-"`
	CollectionGeneration  sql.NullInt64 `json:"-"`
	CollectionActiveSince sql.NullTime  `json:"-"`
	ScheduleGeneration    sql.NullInt64 `json:"-"`
	ScheduleActiveSince   sql.NullTime  `json:"-"`
}

func invalidAutomationDefinition(message string) error {
	return invalid("invalid_automation_definition", message)
}

func validateAutomationDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	return validateAutomationDefinitionFor(ctx, tx, tenantID, projectID, configRevision, trigger, conditions, action, false)
}

func validateAutomationExecutionDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	return validateAutomationDefinitionFor(ctx, tx, tenantID, projectID, configRevision, trigger, conditions, action, true)
}

func validateAutomationDefinitionFor(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction, executing bool) error {
	if err := validateAutomationTriggerShape(trigger, conditions, action); err != nil {
		return err
	}
	if trigger.EventType == automationRecurringScheduledEvent {
		return nil
	}
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	// Scheduled node, dwell and collection queries match the record's pinned
	// workflow. Node recipient actions also recheck the event's pinned source.
	checkWorkflow := !executing || (!isAutomationNodeDeadline(trigger) && trigger.EventType != automationDwellEventType &&
		trigger.EventType != automationCollectionEventType &&
		!(action.Kind == automationSendNotification && action.includesRecipient(automationNotificationTriggerNodeAssignees)))
	var definition *ProjectDefinition
	if action.Kind == "create_record" || (!executing && action.Kind == automationTransitionStatus) ||
		(action.Kind == automationSendNotification && action.includesRecipient(automationNotificationRoles)) || (checkWorkflow &&
		(trigger.StatusID != "" || trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.WorkflowID != "" ||
			collectionFiltersNeedWorkflows(trigger.Collection))) {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, configRevision)
		if err != nil {
			return err
		}
		definition = &loaded
	}
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	if !executing {
		return validateAutomationReferences(kinds, definition, trigger, conditions, action)
	}
	// The action's exact state edge is checked against the work item's pinned
	// workflow when executing it. Adopting a release can change that edge for new items.
	return validateAutomationReferencesWithWorkflowCheck(kinds, definition, trigger, conditions, action, checkWorkflow)
}

func validateAutomationTriggerShape(trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	if trigger.EventType == automationRecurringScheduledEvent || action.Kind == automationSendMetricDigest {
		return validateMetricDigestAutomation(trigger, conditions, action)
	}
	if trigger.Schedule != nil || action.Charts != nil || action.MemberIDs != nil {
		return invalidAutomationDefinition("定时循环、度量图表和直接收件人仅用于度量摘要")
	}
	if trigger.Dwell != nil && trigger.EventType != automationDwellEventType {
		return invalidAutomationDefinition("只有停留时长触发器可以配置停留条件")
	}
	if trigger.Collection != nil && trigger.EventType != automationCollectionEventType {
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
		"work_item.node_activated", recordAssigneesChangedEvent:
		if trigger.Deadline != nil {
			return invalidAutomationDefinition("只有日期到达触发器可以配置日期、偏移、时间和时区")
		}
	case automationDeadlineEventType:
		if err := validateAutomationDeadlineTrigger(trigger); err != nil {
			return err
		}
	case automationDwellEventType:
		if err := validateAutomationDwellTrigger(trigger); err != nil {
			return err
		}
	case automationCollectionEventType:
		if err := validateAutomationCollectionTrigger(trigger, conditions); err != nil {
			return err
		}
	default:
		return invalidAutomationDefinition("请选择受支持的工作项触发事件")
	}
	if trigger.FieldID != "" && trigger.EventType != "work_item.updated" && trigger.EventType != automationDeadlineEventType {
		return invalidAutomationDefinition("只有工作项更新事件可按变更字段触发")
	}
	if trigger.StatusID != "" && trigger.EventType != "work_item.status_changed" && trigger.EventType != automationDwellEventType {
		return invalidAutomationDefinition("只有状态流转事件可按目标状态触发")
	}
	if (trigger.NodeID != "" || trigger.WorkflowID != "") && trigger.EventType != "work_item.node_completed" &&
		trigger.EventType != "work_item.node_activated" && !isAutomationScheduledTrigger(trigger) {
		return invalidAutomationDefinition("只有节点激活或完成事件可按工作流或节点触发")
	}
	if !configIdentifier.MatchString(trigger.TypeID) || len(conditions) > 20 || len(action.Values) > 80 {
		return invalidAutomationDefinition("请选择触发工作项类型，检查条件与字段数量")
	}
	return validateAutomationActionShape(trigger, action)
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
	if err := validateAutomationCollectionFilters(schedule.Filters); err != nil {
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
	if schedule.StartDate == "" || !validScheduleDate(schedule.StartDate) ||
		(schedule.EndDate != "" && (!validScheduleDate(schedule.EndDate) || schedule.EndDate < schedule.StartDate)) {
		return invalidAutomationDefinition("请选择有效的开始日期及其后可选的结束日期")
	}
	if !validAutomationLocalTime(schedule.LocalTime) || !validAutomationTimeZone(schedule.TimeZone) {
		return invalidAutomationDefinition("请提供 24 小时制 HH:MM 的当地时间和有效的 IANA 时区或 UTC")
	}
	switch schedule.Frequency {
	case automationCollectionDay:
		if schedule.Weekday != 0 || schedule.MonthDay != 0 {
			return invalidAutomationDefinition("按日执行时不使用每周或每月的日期选项")
		}
	case automationCollectionWeek:
		if schedule.Weekday < 1 || schedule.Weekday > 7 || schedule.MonthDay != 0 {
			return invalidAutomationDefinition("按周执行时须选择星期一至星期日")
		}
	case automationCollectionMonth:
		if schedule.Weekday != 0 || (schedule.MonthDay != -1 && (schedule.MonthDay < 1 || schedule.MonthDay > 31)) {
			return invalidAutomationDefinition("按月执行时须选择 1 至 31 日或当月最后一天")
		}
	default:
		return invalidAutomationDefinition("请选择按日、按周或按月执行")
	}
	return nil
}

func validateAutomationNodeIDs(trigger AutomationTrigger) error {
	if !isAutomationNodeDeadline(trigger) && !isAutomationNodeDwell(trigger) {
		return invalidAutomationDefinition("只有节点计划日期和节点停留触发器可以选择多个节点")
	}
	if trigger.NodeID != "" || len(trigger.NodeIDs) < 1 || len(trigger.NodeIDs) > maxProjectNodeFlowNodes {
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
	case automationDwellStatus:
		if !configIdentifier.MatchString(trigger.StatusID) || trigger.NodeID != "" ||
			(trigger.WorkflowID != "" && !configIdentifier.MatchString(trigger.WorkflowID)) {
			return invalidAutomationDefinition("状态停留触发器须选择有效状态，并可限定状态工作流")
		}
	case automationDwellNode:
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
	case automationDeadlinePlannedDueDate:
		if trigger.FieldID != "" {
			return invalidAutomationDefinition("使用计划截止日期时无需选择日期字段")
		}
	case automationDeadlineDateField:
		if !configIdentifier.MatchString(trigger.FieldID) {
			return invalidAutomationDefinition("请选择有效的日期字段")
		}
	case automationDeadlineNodePlannedStart, automationDeadlineNodePlannedDue:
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
	if (deadline.Source == automationDeadlinePlannedDueDate || deadline.Source == automationDeadlineDateField) &&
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
		if recurrence.StopWhen != nil && (len(recurrence.StopWhen) < 1 || len(recurrence.StopWhen) > 20) {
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

func validateAutomationReferences(kinds map[string]Type, definition *ProjectDefinition,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error {
	if err := validateAutomationReferencesWithWorkflowCheck(kinds, definition, trigger, conditions, action, true); err != nil {
		return err
	}
	if action.Kind == automationTransitionStatus {
		return validateAutomationStatusTransition(kinds[trigger.TypeID], definition, action)
	}
	return nil
}

func validateAutomationReferencesWithWorkflowCheck(kinds map[string]Type, definition *ProjectDefinition,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction, checkWorkflow bool) error {
	source := kinds[trigger.TypeID]
	if source.ID == "" || source.Visibility == participantsRecordVisibility || len(source.ReadGroupIDs) != 0 {
		return invalidAutomationDefinition("触发工作项类型须存在并对项目公开")
	}
	if checkWorkflow {
		var err error
		if trigger.EventType == automationDwellEventType && trigger.Dwell != nil && trigger.Dwell.Source == automationDwellStatus {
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
		if trigger.EventType == automationDeadlineEventType && field.Kind != "date" {
			return invalidAutomationDefinition("日期到达触发器须使用实际存储的日期字段")
		}
		if field.Kind == formulaFieldKind {
			return invalidAutomationDefinition("公式字段不会产生字段变更事件，请选择实际写入的字段作为触发条件")
		}
	}
	if !validAutomationConditionReferences(sourceFields, conditions) {
		return invalidAutomationDefinition("条件须比较公开可读的受支持字段，并提供有效的标量值")
	}
	if trigger.Collection != nil {
		if err := validateAutomationCollectionFilterReferences(trigger.Collection.Filters, source, sourceFields, definition, checkWorkflow); err != nil {
			return err
		}
	}
	if deadline := trigger.Deadline; deadline != nil && deadline.Recurrence != nil {
		if err := validateAutomationRecurrenceConditions(source, deadline.Recurrence.StopWhen); err != nil {
			return err
		}
	}

	target := source
	if err := validateAutomationActionShape(trigger, action); err != nil {
		return err
	}
	switch action.Kind {
	case "set_fields":
		if action.TypeID != "" || action.Title != "" || len(action.Values) == 0 {
			return invalidAutomationDefinition("设置字段须填写当前工作项的目标字段及值")
		}
	case "create_record":
		target = kinds[action.TypeID]
		if target.ID == "" || target.Visibility == participantsRecordVisibility || len(target.ReadGroupIDs) != 0 {
			return invalidAutomationDefinition("创建工作项的类型须存在并对项目公开")
		}
		if _, err := normalizeTitle(action.Title); err != nil {
			return invalidAutomationDefinition("创建工作项须填写有效的标题")
		}
	case automationSendNotification:
		if err := validateNotificationTemplate(action.NotificationTemplate, source.Fields, true); err != nil {
			return err
		}
		if err := validateAutomationNotificationRoleReferences(definition, source.ID, action); err != nil {
			return err
		}
		if checkWorkflow && action.includesRecipient(automationNotificationTriggerNodeAssignees) {
			return validateAutomationNotificationNodeWorkflow(definition, trigger)
		}
		return nil
	case automationSendChannelMessage:
		return validateNotificationTemplate(action.NotificationTemplate, source.Fields, true)
	case automationTransitionStatus:
		return nil
	default:
		return invalidAutomationDefinition("请选择设置字段、创建工作项、状态流转或通知动作")
	}
	targetFields := indexBy(target.Fields, func(field Field) string { return field.ID })
	for id, value := range action.Values {
		field := targetFields[id]
		if fieldValueReferencesMembers(field, value) {
			return invalidAutomationDefinition("自动化动作不能写入人员字段")
		}
		if field.Kind == attachmentFieldKind {
			return invalidAutomationDefinition("自动化动作不能写入附件字段")
		}
		if !automationFieldReadable(field) || len(field.WriteRoleIDs) != 0 || len(field.WriteGroupIDs) != 0 || validateRecordFieldValue(field, value) != nil {
			return invalidAutomationDefinition("动作字段须对项目公开读写，且提供有效值")
		}
	}
	if action.Kind == "create_record" {
		return validateAutomationCreation(definition, target, action.Values)
	}
	return nil
}

func validateAutomationRecurrenceConditions(source Type, stopWhen []AutomationCondition) error {
	if len(stopWhen) != 0 && !validAutomationConditionReferences(indexBy(source.Fields, func(field Field) string { return field.ID }), stopWhen) {
		return invalidAutomationDefinition("停止条件须比较公开可读的受支持字段，并提供有效的标量值")
	}
	return nil
}

func validAutomationConditionReferences(fields map[string]Field, conditions []AutomationCondition) bool {
	for _, condition := range conditions {
		field := fields[condition.FieldID]
		if !automationFieldReadable(field) || !automationConditionFieldKind(field.Kind) || recordValueCleared(condition.Equals) ||
			validateRecordFieldValue(field, condition.Equals) != nil {
			return false
		}
	}
	return true
}

func validateAutomationDwellStatus(definition *ProjectDefinition, source Type, trigger AutomationTrigger) error {
	var workflowIDs []string
	if definition != nil {
		kind, err := configuredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	isNonterminal := func(statuses []WorkflowStatus) bool {
		category := workflowStatusCategory(statuses, trigger.StatusID)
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
		kind, err := configuredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	if len(workflowIDs) == 0 && trigger.StatusID != "" && workflowHasStatus(source.Workflow, trigger.StatusID) {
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

func validateAutomationCreation(definition *ProjectDefinition, target Type, values map[string]json.RawMessage) error {
	if definition == nil {
		for _, field := range target.Fields {
			if field.Required && !recordFormHasRequiredValue(field, values[field.ID]) {
				return invalidAutomationDefinition("创建动作须提供工作项类型的必填字段")
			}
		}
		return nil
	}
	config := *definition
	kind, err := configuredProjectType(config, target.ID)
	if err != nil {
		return err
	}
	resolved, err := recordDefaults(values, config, kind)
	if err == nil {
		err = validateCreateFormFields(config, kind, resolved)
	}
	if err != nil {
		return invalidAutomationDefinition("创建动作须提供工作项类型及创建表单的必填字段")
	}
	if generatedRecordNeedsBusinessLine(kind.BusinessLineForm, resolved, nil) {
		return invalidAutomationDefinition("自动创建的工作项须配置可用的业务线默认规则")
	}
	key := generatedBusinessLineRoutingKey(kind)
	inactiveRoleIDs, err := effectiveInactiveRecordRoleIDs(kind, nil, key, resolved)
	if err != nil {
		return err
	}
	if err := validateCreateFormRoles(config, kind, nil, inactiveRoleIDs...); err != nil {
		return invalidAutomationDefinition("创建动作不能使用要求指派流程角色的工作项类型")
	}
	if key != "" {
		flow := selectRecordCreationWorkflowForBusinessLine(kind, "", resolved, key)
		if hasRequiredCrossSpaceField(kind, flow) {
			return invalidAutomationDefinition("业务线默认选择的工作流含须手动填写的跨空间关联字段")
		}
	}
	return nil
}
