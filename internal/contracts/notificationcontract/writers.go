package notificationcontract

import (
	"context"
	"database/sql"
	"time"
)

// NotificationEvent identifies the event written in the caller's transaction.
type NotificationEvent struct {
	ID, Type, TenantID, ProjectID, ActorMemberID string
	OccurredAt                                   time.Time
}

type FollowerWrite struct {
	Event                       NotificationEvent
	RecordID, CommentID, NodeID string
	Attempt                     int
	RoleChangeCheck             func(context.Context, *sql.Tx) (bool, error)
}

type CommentMentionWrite struct {
	Event               NotificationEvent
	RecordID, CommentID string
	CommentRevision     int64
	MemberIDs           []string
}

type ReviewIssueWrite struct {
	Event                                       NotificationEvent
	RecordID, IssueRecordID, WorkflowID, NodeID string
	CanReadRestrictedNode                       func(context.Context, *sql.Tx, string, string, []byte) (bool, error)
}

type RecordImportWrite struct {
	Event    NotificationEvent
	ImportID string
}

type SpaceAccessNotificationKind string

const (
	SpaceAccessReviewNotification SpaceAccessNotificationKind = "space_access_review"
	SpaceAccessResultNotification SpaceAccessNotificationKind = "space_access_result"
)

type SpaceAccessNotificationWrite struct {
	TenantID, SpaceID, RequestID string
	Kind                         SpaceAccessNotificationKind
	Recipients                   []string
	OccurredAt                   time.Time
}

type AutomationInboxWrite struct {
	TenantID, ProjectID, RunID, RecordID, NodeID string
	Attempt                                      int
	Recipients                                   []string
	Template                                     []byte
}

type MetricDigestInboxWrite struct {
	TenantID, ProjectID, RunID string
	Recipients                 []string
}

// Writer contains commands that join the transaction supplying the notification facts.
type Writer struct {
	EnqueueChannelDelivery      func(context.Context, *sql.Tx, ChannelDelivery) error
	CancelRuleChannelDeliveries func(context.Context, *sql.Tx, string, string, string) error
	AppendFollowerNotifications func(context.Context, *sql.Tx, FollowerWrite) error
	WriteFollowerNotifications  func(context.Context, *sql.Tx, FollowerWrite, []string) error
	NotifyNodeConsentRevoked    func(context.Context, *sql.Tx, string, []string) error
	NotifyAgentRun              func(context.Context, *sql.Tx, string, string, string, int64, string) error
	AppendCommentMention        func(context.Context, *sql.Tx, CommentMentionWrite) error
	AppendReviewIssue           func(context.Context, *sql.Tx, ReviewIssueWrite) error
	AppendRecordImport          func(context.Context, *sql.Tx, RecordImportWrite) error
	AppendSpaceAccess           func(context.Context, *sql.Tx, SpaceAccessNotificationWrite) error
	WriteAutomationInbox        func(context.Context, *sql.Tx, AutomationInboxWrite) error
	EnqueueMetricDigestInbox    func(context.Context, *sql.Tx, MetricDigestInboxWrite) (int, error)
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
