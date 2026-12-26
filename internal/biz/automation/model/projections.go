package model

import (
	"time"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

type RecordPageQuery struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type AutomationCollectionActionIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type AutomationPreviewInput struct {
	EventID          string `json:"eventId,omitempty"`
	RecordID         string `json:"recordId,omitempty"`
	NodeID           string `json:"nodeId,omitempty"`
	ExpectedRevision *int64 `json:"expectedRevision,omitempty"`
}

type AutomationAssigneeResult struct {
	AssignedCount int      `json:"assignedCount"`
	ExcludedCount int      `json:"excludedCount"`
	MemberIDs     []string `json:"memberIds,omitempty"`
}

type AutomationPreviewStep struct {
	Kind                string                                      `json:"kind"`
	Status              string                                      `json:"status"`
	ReasonCode          string                                      `json:"reasonCode,omitempty"`
	RecipientResolution []AutomationNotificationRecipientResolution `json:"recipientResolution,omitempty"`
	AssigneeResult      *AutomationAssigneeResult                   `json:"assigneeResult,omitempty"`
}

type AutomationPreview struct {
	RuleID              string                                      `json:"ruleId"`
	RuleRevision        int64                                       `json:"ruleRevision"`
	EventID             string                                      `json:"eventId,omitempty"`
	ScheduledFor        *time.Time                                  `json:"scheduledFor,omitempty"`
	OccurrenceDate      string                                      `json:"occurrenceDate,omitempty"`
	DatePhase           string                                      `json:"datePhase,omitempty"`
	SourceRecordID      string                                      `json:"sourceRecordId,omitempty"`
	SourceNodeID        string                                      `json:"sourceNodeId,omitempty"`
	SourceNodeAttempt   int                                         `json:"sourceNodeAttempt,omitempty"`
	SourceStatusID      string                                      `json:"sourceStatusId,omitempty"`
	SourceEnteredAt     *time.Time                                  `json:"sourceEnteredAt,omitempty"`
	ActionKind          string                                      `json:"actionKind"`
	Status              string                                      `json:"status"`
	ReasonCode          string                                      `json:"reasonCode,omitempty"`
	RecipientResolution []AutomationNotificationRecipientResolution `json:"recipientResolution,omitempty"`
	Steps               []AutomationPreviewStep                     `json:"steps,omitempty"`
}

type AutomationRunStep struct {
	Kind            string                                                `json:"kind"`
	Status          string                                                `json:"status"`
	ReasonCode      string                                                `json:"reasonCode,omitempty"`
	ResultRecordID  string                                                `json:"resultRecordId,omitempty"`
	ChannelDelivery *notificationmodel.NotificationChannelDeliveryReceipt `json:"channelDelivery,omitempty"`
	AssigneeResult  *AutomationAssigneeResult                             `json:"assigneeResult,omitempty"`
}

type AutomationRun struct {
	ID                string                                                `json:"id"`
	OriginKind        string                                                `json:"originKind"`
	RuleID            string                                                `json:"ruleId"`
	RuleRevision      int64                                                 `json:"ruleRevision"`
	EventID           string                                                `json:"eventId,omitempty"`
	ScheduledFor      *time.Time                                            `json:"scheduledFor,omitempty"`
	OccurrenceDate    string                                                `json:"occurrenceDate,omitempty"`
	DatePhase         string                                                `json:"datePhase,omitempty"`
	CollectionBatchID string                                                `json:"collectionBatchId,omitempty"`
	SourceRecordID    string                                                `json:"sourceRecordId,omitempty"`
	SourceNodeID      string                                                `json:"sourceNodeId,omitempty"`
	SourceNodeAttempt int                                                   `json:"sourceNodeAttempt,omitempty"`
	SourceStatusID    string                                                `json:"sourceStatusId,omitempty"`
	SourceEnteredAt   *time.Time                                            `json:"sourceEnteredAt,omitempty"`
	ResultRecordID    string                                                `json:"resultRecordId,omitempty"`
	Status            string                                                `json:"status"`
	ReasonCode        string                                                `json:"reasonCode,omitempty"`
	ProcessedAt       time.Time                                             `json:"processedAt"`
	ChannelDelivery   *notificationmodel.NotificationChannelDeliveryReceipt `json:"channelDelivery,omitempty"`
	Steps             []AutomationRunStep                                   `json:"steps,omitempty"`
}

type AutomationRunPage struct {
	Items      []AutomationRun `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

type AutomationCollectionSample struct {
	RecordID            string                                      `json:"recordId"`
	Title               string                                      `json:"title"`
	ActionStatus        string                                      `json:"actionStatus,omitempty"`
	ReasonCode          string                                      `json:"reasonCode,omitempty"`
	RecipientResolution []AutomationNotificationRecipientResolution `json:"recipientResolution,omitempty"`
	Steps               []AutomationPreviewStep                     `json:"steps,omitempty"`
}

type AutomationCollectionPreview struct {
	NextScheduledFor *time.Time                       `json:"nextScheduledFor,omitempty"`
	FilterDate       string                           `json:"filterDate,omitempty"`
	Samples          []AutomationCollectionSample     `json:"samples"`
	Truncated        bool                             `json:"truncated"`
	ActionIssue      *AutomationCollectionActionIssue `json:"actionIssue,omitempty"`
}

type AutomationCollectionBatch struct {
	ID             string     `json:"id"`
	RuleRevision   int64      `json:"ruleRevision"`
	OccurrenceDate string     `json:"occurrenceDate"`
	ScheduledFor   time.Time  `json:"scheduledFor"`
	Status         string     `json:"status"`
	MatchedCount   int        `json:"matchedCount"`
	SucceededCount int        `json:"succeededCount"`
	FailedCount    int        `json:"failedCount"`
	SkippedCount   int        `json:"skippedCount"`
	StartedAt      time.Time  `json:"startedAt"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
}

type AutomationCollectionBatchPage struct {
	Items      []AutomationCollectionBatch `json:"items"`
	NextCursor string                      `json:"nextCursor,omitempty"`
}
