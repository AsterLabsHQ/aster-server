package notification

import (
	"context"
	"database/sql"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

type FollowerWrite struct {
	Event                       notificationmodel.NotificationEvent
	RecordID, CommentID, NodeID string
	Attempt                     int
	RoleChangeCheck             func(context.Context, *sql.Tx) (bool, error)
}

type ReviewIssueWrite struct {
	Event                                       notificationmodel.NotificationEvent
	RecordID, IssueRecordID, WorkflowID, NodeID string
	CanReadRestrictedNode                       func(context.Context, *sql.Tx, string, string, []byte) (bool, error)
}

// Writer contains commands that join the transaction supplying the notification facts.
type Writer struct {
	EnqueueChannelDelivery      func(context.Context, *sql.Tx, notificationmodel.ChannelDelivery) error
	CancelRuleChannelDeliveries func(context.Context, *sql.Tx, string, string, string) error
	AppendFollowerNotifications func(context.Context, *sql.Tx, FollowerWrite) error
	WriteFollowerNotifications  func(context.Context, *sql.Tx, FollowerWrite, []string) error
	AppendWorkItemAssigned      func(context.Context, *sql.Tx, notificationmodel.WorkItemAssignedWrite) error
	AppendWorkItemNodeAssigned  func(context.Context, *sql.Tx, notificationmodel.WorkItemNodeAssignedWrite) error
	NotifyNodeConsentRevoked    func(context.Context, *sql.Tx, string, []string) error
	NotifyAgentRun              func(context.Context, *sql.Tx, string, string, string, int64, string) error
	AppendCommentMention        func(context.Context, *sql.Tx, notificationmodel.CommentMentionWrite) error
	AppendReviewIssue           func(context.Context, *sql.Tx, ReviewIssueWrite) error
	AppendRecordImport          func(context.Context, *sql.Tx, notificationmodel.RecordImportWrite) error
	AppendSpaceAccess           func(context.Context, *sql.Tx, notificationmodel.SpaceAccessNotificationWrite) error
	WriteAutomationInbox        func(context.Context, *sql.Tx, notificationmodel.AutomationInboxWrite) error
	EnqueueMetricDigestInbox    func(context.Context, *sql.Tx, notificationmodel.MetricDigestInboxWrite) (int, error)
}

type writerContextKey struct{}

// WithWriter attaches a notification Writer to ctx for cross-domain callers.
func WithWriter(ctx context.Context, writer Writer) context.Context {
	return context.WithValue(ctx, writerContextKey{}, writer)
}

// WriterFrom returns the notification Writer attached to ctx, if any.
func WriterFrom(ctx context.Context) (Writer, bool) {
	writer, ok := ctx.Value(writerContextKey{}).(Writer)
	return writer, ok
}
