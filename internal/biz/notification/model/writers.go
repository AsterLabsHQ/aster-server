package model

import "time"

// NotificationEvent identifies the event written in the caller's transaction.
type NotificationEvent struct {
	ID, Type, TenantID, ProjectID, ActorMemberID string
	OccurredAt                                   time.Time
}

type CommentMentionWrite struct {
	Event               NotificationEvent
	RecordID, CommentID string
	CommentRevision     int64
	MemberIDs           []string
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

type WorkItemAssignedWrite struct {
	Event     NotificationEvent
	RecordID  string
	MemberIDs []string
}

// WorkItemNodeAssignedWrite notifies newly effective handlers of active nodes.
// Exactly one source mode is populated: an activated node (NodeID + Attempt),
// newly activated nodes from migration (NodeIDs), explicit member additions
// (NodeID + MemberIDs), or role additions (ChangedRoleIDs + prior role maps).
type WorkItemNodeAssignedWrite struct {
	Event                   NotificationEvent
	RecordID                string
	NodeID                  string
	Attempt                 int
	NodeIDs                 []string
	MemberIDs               []string
	ChangedRoleIDs          []string
	BeforeRolesJSON         []byte
	BeforeInactiveRolesJSON []byte
}
