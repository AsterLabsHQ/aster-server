// Package model defines notification values shared with legacy transaction callers.
package model

import "time"

type NotificationChannel struct {
	ID                string    `json:"id"`
	SpaceID           string    `json:"spaceId"`
	Name              string    `json:"name"`
	Kind              string    `json:"kind"`
	EndpointHost      string    `json:"endpointHost"`
	Enabled           bool      `json:"enabled"`
	SigningConfigured bool      `json:"signingConfigured"`
	Revision          int64     `json:"revision"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type NotificationChannelChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type NotificationChannelResult struct {
	Channel       NotificationChannel `json:"channel"`
	WebhookSecret string              `json:"webhookSecret,omitempty"`
}

type CreateNotificationChannelInput struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	EndpointURL   string `json:"endpointUrl"`
	SigningSecret string `json:"signingSecret,omitempty"`
	Enabled       *bool  `json:"enabled,omitempty"`
}

type UpdateNotificationChannelInput struct {
	ExpectedRevision    int64   `json:"expectedRevision"`
	Name                *string `json:"name,omitempty"`
	EndpointURL         *string `json:"endpointUrl,omitempty"`
	SigningSecret       *string `json:"signingSecret,omitempty"`
	Enabled             *bool   `json:"enabled,omitempty"`
	RotateWebhookSecret bool    `json:"rotateWebhookSecret,omitempty"`
}

// Content is the rendered notification projection. The outbound sender selects public fields only.
type Content struct {
	Title          string                     `json:"title"`
	Paragraphs     []string                   `json:"paragraphs,omitempty"`
	Fields         []NotificationContentField `json:"fields,omitempty"`
	Link           *NotificationLink          `json:"link,omitempty"`
	Actions        []NotificationAction       `json:"actions,omitempty"`
	MetricDigest   *MetricDigestContent       `json:"metricDigest,omitempty"`
	DigestURL      string                     `json:"digestUrl,omitempty"`
	ErrorReportURL string                     `json:"errorReportUrl,omitempty"`
	WorkItem       *NotificationWorkItem      `json:"workItem,omitempty"`
	StatusChange   *NotificationStatusChange  `json:"statusChange,omitempty"`
	ImportResult   *NotificationImportResult  `json:"importResult,omitempty"`
	Node           *NotificationNode          `json:"node,omitempty"`
	Due            *NotificationDue           `json:"due,omitempty"`
}

// NotificationWorkItem names the work item, so that a client can write the
// notice in its own language.
type NotificationWorkItem struct {
	Title       string `json:"title"`
	DisplayCode string `json:"displayCode,omitempty"`
}

// NotificationStatusChange has a name for each status that the current
// workflow of the work item still has.
type NotificationStatusChange struct {
	PreviousStatus     string `json:"previousStatus"`
	PreviousStatusName string `json:"previousStatusName,omitempty"`
	Status             string `json:"status"`
	StatusName         string `json:"statusName,omitempty"`
}

// NotificationImportResult counts the rows of a finished import.
type NotificationImportResult struct {
	FileName      string `json:"fileName,omitempty"`
	TotalRows     int    `json:"totalRows"`
	CreatedRows   int    `json:"createdRows"`
	UpdatedRows   *int   `json:"updatedRows,omitempty"`
	UnchangedRows *int   `json:"unchangedRows,omitempty"`
	FailedRows    int    `json:"failedRows"`
	SkippedRows   int    `json:"skippedRows"`
}

// NotificationNode identifies the workflow node of a node-scoped personal notice.
type NotificationNode struct {
	NodeID      string `json:"nodeId"`
	NodeName    string `json:"nodeName,omitempty"`
	NodeAttempt int    `json:"nodeAttempt"`
}

const (
	DuePhaseSoon    = "due_soon"
	DuePhaseOverdue = "overdue"
)

// NotificationDue describes the reminder phase and civil date of a due notice.
type NotificationDue struct {
	Phase   string `json:"phase"`
	DueDate string `json:"dueDate"`
}

type NotificationContentField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type NotificationLink struct {
	ProjectID   string `json:"projectId"`
	WorkItemID  string `json:"workItemId"`
	URL         string `json:"url,omitempty"`
	NodeID      string `json:"nodeId,omitempty"`
	NodeAttempt int    `json:"nodeAttempt,omitempty"`
	CommentID   string `json:"commentId,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
	RecycleBin  bool   `json:"recycleBin,omitempty"`
}

type MetricDigestContent struct {
	ScheduledFor time.Time           `json:"scheduledFor"`
	Charts       []MetricDigestChart `json:"charts"`
}

type MetricDigestChart struct {
	Available bool                        `json:"available"`
	Chart     *MetricChartRef             `json:"chart,omitempty"`
	Name      string                      `json:"name"`
	URL       string                      `json:"url,omitempty"`
	Columns   []string                    `json:"columns,omitempty"`
	Rows      [][]*string                 `json:"rows,omitempty"`
	Truncated bool                        `json:"truncated,omitempty"`
	Snapshot  *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
}

type MetricChartRef struct {
	Kind      string `json:"kind"`
	ChartID   string `json:"chartId"`
	ProjectID string `json:"projectId,omitempty"`
	ViewID    string `json:"viewId,omitempty"`
	BoardID   string `json:"boardId,omitempty"`
	RecordID  string `json:"recordId,omitempty"`
}

type MetricChartSnapshotSummary struct {
	ID            string    `json:"id"`
	CapturedAt    time.Time `json:"capturedAt"`
	ChartRevision int64     `json:"chartRevision"`
}

// ChannelDelivery describes a channel selected in the caller's transaction.
type ChannelDelivery struct {
	TenantID, ProjectID, RunID, RecordID, SpaceID, ChannelID, ChannelKind string
	Generation                                                            int64
	Template                                                              []byte
}
