// Package automationkit shares automation contracts with workitem and definition code.
package automationcontract

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/contracts/notificationcontract"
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
	FieldID string          `json:"fieldId"`
	Equals  json.RawMessage `json:"equals"`
}

type AutomationAction struct {
	Kind                 string                                     `json:"kind"`
	TypeID               string                                     `json:"typeId,omitempty"`
	Title                string                                     `json:"title,omitempty"`
	Values               map[string]json.RawMessage                 `json:"values,omitempty"`
	WorkflowID           string                                     `json:"workflowId,omitempty"`
	FromStatusID         string                                     `json:"fromStatusId,omitempty"`
	ToStatusID           string                                     `json:"toStatusId,omitempty"`
	Recipients           []AutomationNotificationRecipient          `json:"recipients,omitempty"`
	NotificationTemplate *notificationcontract.NotificationTemplate `json:"notificationTemplate,omitempty"`
	ChannelID            string                                     `json:"channelId,omitempty"`
	Charts               []notificationcontract.MetricChartRef      `json:"charts,omitempty"`
	MemberIDs            []string                                   `json:"memberIds,omitempty"`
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

type AutomationRuleRevision struct {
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
	ID         string                `json:"id"`
	Name       string                `json:"name"`
	Trigger    AutomationTrigger     `json:"trigger"`
	Conditions []AutomationCondition `json:"conditions"`
	Action     AutomationAction      `json:"action"`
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
	case "send_notification", "send_channel_message":
		action.NotificationTemplate = action.NotificationTemplate.Normalized()
	case "send_metric_digest":
		action.MemberIDs = slices.Clone(action.MemberIDs)
		slices.Sort(action.MemberIDs)
	}
}

func (action AutomationAction) IncludesRecipient(kind string) bool {
	return slices.ContainsFunc(action.Recipients, func(selector AutomationNotificationRecipient) bool { return selector.Kind == kind })
}
