// Package model shares automation contracts with workitem and definition code.
package model

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	MaxAutomationActions                = 10
	MaxAutomationConditions             = 20
	MaxAutomationConditionListItems     = 50
	MaxAutomationConditionTextRunes     = 1000
	MaxAutomationConditionListItemRunes = 128

	AutomationSetAssignees = "set_assignees"

	ConditionMatchAll = "all"
	ConditionMatchAny = "any"

	ConditionOperatorEquals    = "eq"
	ConditionOperatorNotEquals = "ne"
	ConditionOperatorAnyOf     = "any_of"
	ConditionOperatorNoneOf    = "none_of"
	ConditionOperatorGreater   = "gt"
	ConditionOperatorLess      = "lt"
	ConditionOperatorContains  = "contains"
	ConditionOperatorIsEmpty   = "is_empty"
	ConditionOperatorIsSet     = "is_set"

	ConditionPropertyStatus   = "status"
	ConditionPropertyAssignee = "assignee"
	ConditionPropertyType     = "type"
	ConditionPropertyDueDate  = "due_date"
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

type AutomationCondition struct {
	FieldID  string          `json:"fieldId,omitempty"`
	Property string          `json:"property,omitempty"`
	Operator string          `json:"operator,omitempty"`
	Equals   json.RawMessage `json:"equals,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
}

func (condition AutomationCondition) EffectiveOperator() string {
	if condition.Operator == "" {
		return ConditionOperatorEquals
	}
	return condition.Operator
}

func (condition AutomationCondition) EffectiveOperand() json.RawMessage {
	if len(condition.Value) > 0 {
		return condition.Value
	}
	return condition.Equals
}

// Normalize keeps equals as the canonical stored operand with the default
// operator omitted so old rules, templates and clients keep identical JSON.
func (condition *AutomationCondition) Normalize() {
	if condition.EffectiveOperator() == ConditionOperatorEquals {
		condition.Operator = ""
		if len(condition.Equals) == 0 && len(condition.Value) > 0 {
			condition.Equals = slices.Clone(condition.Value)
			condition.Value = nil
		}
	}
}

type AutomationAction struct {
	Kind                 string                                  `json:"kind"`
	TypeID               string                                  `json:"typeId,omitempty"`
	Title                string                                  `json:"title,omitempty"`
	Values               map[string]json.RawMessage              `json:"values,omitempty"`
	StartDate            *string                                 `json:"startDate,omitempty"`
	DueDate              *string                                 `json:"dueDate,omitempty"`
	WorkflowID           string                                  `json:"workflowId,omitempty"`
	FromStatusID         string                                  `json:"fromStatusId,omitempty"`
	ToStatusID           string                                  `json:"toStatusId,omitempty"`
	Recipients           []AutomationNotificationRecipient       `json:"recipients,omitempty"`
	NotificationTemplate *notificationmodel.NotificationTemplate `json:"notificationTemplate,omitempty"`
	ChannelID            string                                  `json:"channelId,omitempty"`
	Charts               []notificationmodel.MetricChartRef      `json:"charts,omitempty"`
	MemberIDs            []string                                `json:"memberIds,omitempty"`
	Assignees            *AutomationAssignees                    `json:"assignees,omitempty"`
}

type AutomationAssignees struct {
	Kind             string   `json:"kind"`
	MemberIDs        []string `json:"memberIds,omitempty"`
	RoleID           string   `json:"roleId,omitempty"`
	Mode             string   `json:"mode"`
	OnlyIfUnassigned bool     `json:"onlyIfUnassigned,omitempty"`
}

func (action AutomationAction) ValidateAssignees() error {
	target := action.Assignees
	if action.Kind != AutomationSetAssignees || target == nil {
		return errs.Invalid("invalid_automation_definition", "指派负责人须指定指派对象")
	}
	// Reject unrelated inputs even when the command bypasses HTTP validation.
	action.Kind, action.Assignees = "", nil
	if !action.IsZero() {
		return errs.Invalid("invalid_automation_definition", "指派负责人只能配置指派对象和指派方式")
	}
	if target.Mode != "replace" && target.Mode != "add" {
		return errs.Invalid("invalid_automation_definition", "指派方式须为替换或追加")
	}
	switch target.Kind {
	case "members":
		if target.RoleID == "" && len(target.MemberIDs) > 0 && validate.ValidDefinitionIDs(target.MemberIDs, 10) {
			return nil
		}
		return errs.Invalid("invalid_automation_definition", "指定负责人须填写 1 至 10 个不同的项目成员标识")
	case "creator":
		if target.MemberIDs == nil && target.RoleID == "" {
			return nil
		}
	case "role":
		if target.MemberIDs == nil && ValidIdentifier(target.RoleID) {
			return nil
		}
	}
	return errs.Invalid("invalid_automation_definition", "请选择指定成员、工作项创建人或一个工作项角色")
}

func (action AutomationAction) IsZero() bool {
	return action.Kind == "" && action.TypeID == "" && action.Title == "" && action.Values == nil &&
		action.StartDate == nil && action.DueDate == nil &&
		action.WorkflowID == "" && action.FromStatusID == "" && action.ToStatusID == "" &&
		action.Recipients == nil && action.NotificationTemplate == nil && action.ChannelID == "" &&
		action.Charts == nil && action.MemberIDs == nil && action.Assignees == nil
}

func (action AutomationAction) Clone() AutomationAction {
	copied := action
	if action.Values != nil {
		copied.Values = make(map[string]json.RawMessage, len(action.Values))
		for k, v := range action.Values {
			copied.Values[k] = slices.Clone(v)
		}
	}
	if action.StartDate != nil {
		v := *action.StartDate
		copied.StartDate = &v
	}
	if action.DueDate != nil {
		v := *action.DueDate
		copied.DueDate = &v
	}
	if action.Recipients != nil {
		copied.Recipients = slices.Clone(action.Recipients)
		for i := range copied.Recipients {
			copied.Recipients[i].MemberIDs = slices.Clone(copied.Recipients[i].MemberIDs)
			copied.Recipients[i].RoleIDs = slices.Clone(copied.Recipients[i].RoleIDs)
		}
	}
	if action.NotificationTemplate != nil {
		copied.NotificationTemplate = action.NotificationTemplate.Normalized()
	}
	copied.Charts = slices.Clone(action.Charts)
	copied.MemberIDs = slices.Clone(action.MemberIDs)
	if action.Assignees != nil {
		target := *action.Assignees
		target.MemberIDs = slices.Clone(target.MemberIDs)
		copied.Assignees = &target
	}
	return copied
}

var relativeAutomationDate = regexp.MustCompile(`^today(?:([+-][1-9][0-9]{0,2}))?$`)

// RelativeAutomationDate reads a date of set_dates that depends on the day of the run, such as today+3.
func RelativeAutomationDate(value string) (days int, relative bool) {
	match := relativeAutomationDate.FindStringSubmatch(value)
	if match == nil {
		return 0, false
	}
	if match[1] != "" {
		days, _ = strconv.Atoi(match[1])
	}
	return days, true
}

// ResolveDates replaces the relative dates of set_dates by calendar dates, counted from the day of the run.
func (action AutomationAction) ResolveDates(today time.Time) AutomationAction {
	resolve := func(value *string) *string {
		if value == nil {
			return nil
		}
		if days, relative := RelativeAutomationDate(*value); relative {
			date := today.AddDate(0, 0, days).Format(time.DateOnly)
			return &date
		}
		return value
	}
	action.StartDate, action.DueDate = resolve(action.StartDate), resolve(action.DueDate)
	return action
}

// HasRelativeDates reports whether the action needs the day of the run.
func (action AutomationAction) HasRelativeDates() bool {
	for _, value := range []*string{action.StartDate, action.DueDate} {
		if value != nil {
			if _, relative := RelativeAutomationDate(*value); relative {
				return true
			}
		}
	}
	return false
}

type AutomationRuleInput struct {
	ExpectedRevision int64                 `json:"expectedRevision"`
	Name             string                `json:"name"`
	InstallationID   string                `json:"installationId"`
	Enabled          bool                  `json:"enabled"`
	Trigger          AutomationTrigger     `json:"trigger"`
	ConditionMatch   string                `json:"conditionMatch,omitempty"`
	Conditions       []AutomationCondition `json:"conditions,omitempty"`
	Action           AutomationAction      `json:"action,omitzero"`
	Actions          []AutomationAction    `json:"actions,omitempty"`
}

func ResolveAutomationActions(action AutomationAction, actions []AutomationAction) ([]AutomationAction, bool, error) {
	hasAction := !action.IsZero()
	hasActions := actions != nil
	if hasAction && hasActions {
		return nil, false, errs.Invalid("invalid_automation_definition", "不能同时提供 action 和 actions")
	}
	if hasActions {
		if len(actions) < 1 || len(actions) > MaxAutomationActions {
			return nil, false, errs.Invalid("invalid_automation_definition", "自动化动作数量须为 1 至 10 个")
		}
		result := make([]AutomationAction, len(actions))
		for i, step := range actions {
			result[i] = step.Clone()
		}
		return result, false, nil
	}
	if hasAction {
		return []AutomationAction{action.Clone()}, true, nil
	}
	return nil, false, errs.Invalid("invalid_automation_definition", "请提供 1 至 10 个自动化动作")
}

func NormalizeConditionMatch(value string) (string, error) {
	switch value {
	case "", ConditionMatchAll:
		return ConditionMatchAll, nil
	case ConditionMatchAny:
		return ConditionMatchAny, nil
	default:
		return "", errs.Invalid("invalid_automation_definition", "条件匹配方式须为 all 或 any")
	}
}

func (input AutomationRuleInput) ResolveActions() ([]AutomationAction, bool, error) {
	return ResolveAutomationActions(input.Action, input.Actions)
}

type AutomationRule struct {
	ID             string                `json:"id"`
	ProjectID      string                `json:"projectId"`
	Revision       int64                 `json:"revision"`
	Name           string                `json:"name"`
	InstallationID string                `json:"installationId"`
	Enabled        bool                  `json:"enabled"`
	Trigger        AutomationTrigger     `json:"trigger"`
	ConditionMatch string                `json:"conditionMatch,omitempty"`
	Conditions     []AutomationCondition `json:"conditions"`
	Action         AutomationAction      `json:"action,omitzero"`
	Actions        []AutomationAction    `json:"actions"`
	UpdatedAt      time.Time             `json:"updatedAt"`
}

func (rule AutomationRule) EffectiveConditionMatch() string {
	if rule.ConditionMatch == ConditionMatchAny {
		return ConditionMatchAny
	}
	return ConditionMatchAll
}

func (rule AutomationRule) EffectiveActions() []AutomationAction {
	if len(rule.Actions) > 0 {
		return rule.Actions
	}
	if !rule.Action.IsZero() {
		return []AutomationAction{rule.Action}
	}
	return nil
}

// SyncActions keeps Actions populated and exposes Action only for single-step rules.
func (rule *AutomationRule) SyncActions() {
	actions := rule.EffectiveActions()
	rule.Actions = actions
	if len(actions) == 1 {
		rule.Action = actions[0]
	} else {
		rule.Action = AutomationAction{}
	}
	if rule.ConditionMatch == "" {
		rule.ConditionMatch = ConditionMatchAll
	}
	if rule.Conditions == nil {
		rule.Conditions = []AutomationCondition{}
	}
}

type AutomationNotificationRecipient struct {
	Kind      string   `json:"kind"`
	MemberIDs []string `json:"memberIds,omitempty"`
	RoleIDs   []string `json:"roleIds,omitempty"`
	AddedOnly bool     `json:"addedOnly,omitempty"`
}

type AutomationNotificationRecipientSkip struct {
	MemberID   string `json:"memberId"`
	ReasonCode string `json:"reasonCode"`
}

type AutomationNotificationRecipientResolution struct {
	Kind      string                                `json:"kind"`
	MemberIDs []string                              `json:"memberIds"`
	Skipped   []AutomationNotificationRecipientSkip `json:"skipped"`
}

type AutomationCollectionFilter struct {
	Kind       string   `json:"kind"`
	Operator   string   `json:"operator,omitempty"`
	WorkflowID string   `json:"workflowId,omitempty"`
	StatusIDs  []string `json:"statusIds,omitempty"`
	Categories []string `json:"categories,omitempty"`
	NodeIDs    []string `json:"nodeIds,omitempty"`
	Source     string   `json:"source,omitempty"`
	FromDays   *int     `json:"fromDays,omitempty"`
	ToDays     *int     `json:"toDays,omitempty"`
	FieldID    string   `json:"fieldId,omitempty"`
	NodeID     string   `json:"nodeId,omitempty"`
}

// AutomationTemplate is a portable rule definition. A project binds its own execution identity.
type AutomationTemplate struct {
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Trigger        AutomationTrigger     `json:"trigger"`
	ConditionMatch string                `json:"conditionMatch,omitempty"`
	Conditions     []AutomationCondition `json:"conditions"`
	Action         AutomationAction      `json:"action,omitzero"`
	Actions        []AutomationAction    `json:"actions,omitempty"`
}

func (template AutomationTemplate) EffectiveConditionMatch() string {
	if template.ConditionMatch == ConditionMatchAny {
		return ConditionMatchAny
	}
	return ConditionMatchAll
}

func (template AutomationTemplate) EffectiveActions() []AutomationAction {
	if len(template.Actions) > 0 {
		return template.Actions
	}
	if !template.Action.IsZero() {
		return []AutomationAction{template.Action}
	}
	return nil
}

// SyncActions stores single-step presets in Action only so unchanged old
// templates keep their exact serialized form and digest.
func (template *AutomationTemplate) SyncActions() {
	actions := template.EffectiveActions()
	if len(actions) == 1 {
		template.Action = actions[0]
		template.Actions = nil
	} else {
		template.Action = AutomationAction{}
		template.Actions = actions
	}
	if template.ConditionMatch != ConditionMatchAny {
		template.ConditionMatch = ""
	}
}

func CloneAutomationCollectionFilters(filters []AutomationCollectionFilter) []AutomationCollectionFilter {
	result := slices.Clone(filters)
	for i := range result {
		filter := &result[i]
		filter.StatusIDs = slices.Clone(filter.StatusIDs)
		filter.Categories = slices.Clone(filter.Categories)
		filter.NodeIDs = slices.Clone(filter.NodeIDs)
		if filter.FromDays != nil {
			value := *filter.FromDays
			filter.FromDays = &value
		}
		if filter.ToDays != nil {
			value := *filter.ToDays
			filter.ToDays = &value
		}
	}
	return result
}

func IsScheduledTrigger(trigger AutomationTrigger) bool {
	return trigger.EventType == "work_item.date_reached" || trigger.EventType == "work_item.dwell_elapsed" ||
		trigger.EventType == "automation.collection_scheduled" || trigger.EventType == "automation.recurring_scheduled"
}

func (trigger *AutomationTrigger) NormalizeSelectors() {
	trigger.NodeIDs = slices.Clone(trigger.NodeIDs)
	slices.Sort(trigger.NodeIDs)
	if trigger.Collection != nil && len(trigger.Collection.Filters) > 0 {
		collection := *trigger.Collection
		collection.Filters = CloneAutomationCollectionFilters(collection.Filters)
		for i := range collection.Filters {
			filter := &collection.Filters[i]
			slices.Sort(filter.NodeIDs)
			slices.Sort(filter.StatusIDs)
			slices.Sort(filter.Categories)
		}
		trigger.Collection = &collection
	}
}

func (action *AutomationAction) Normalize() {
	switch action.Kind {
	case "create_record":
		action.Title = strings.TrimSpace(action.Title)
	case "set_dates":
		if action.StartDate != nil {
			value := strings.TrimSpace(*action.StartDate)
			action.StartDate = &value
		}
		if action.DueDate != nil {
			value := strings.TrimSpace(*action.DueDate)
			action.DueDate = &value
		}
	case "send_notification", "send_channel_message":
		action.NotificationTemplate = action.NotificationTemplate.Normalized()
	case "send_metric_digest":
		action.MemberIDs = slices.Clone(action.MemberIDs)
		slices.Sort(action.MemberIDs)
	}
}

func NormalizeConditions(conditions []AutomationCondition) []AutomationCondition {
	if conditions == nil {
		return []AutomationCondition{}
	}
	result := slices.Clone(conditions)
	for i := range result {
		result[i].Normalize()
	}
	return result
}

func (action AutomationAction) IncludesRecipient(kind string) bool {
	return slices.ContainsFunc(action.Recipients, func(selector AutomationNotificationRecipient) bool { return selector.Kind == kind })
}
