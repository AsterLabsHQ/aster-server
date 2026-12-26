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

type FollowerCandidate struct {
	MemberID     string
	ThreadAuthor bool
	Follows      bool
	Mentioned    bool
	FollowMuted  bool
	ReplyMuted   bool
}

// Explicit mentions have a separate event. A direct reply outranks a muted follow.
// When replies are muted, a follower still hears about them like any other comment.
func SelectFollowerRecipients(candidates []FollowerCandidate) (followers, replies []string) {
	for _, candidate := range candidates {
		switch {
		case candidate.Mentioned:
			continue
		case candidate.ThreadAuthor && !candidate.ReplyMuted:
			replies = append(replies, candidate.MemberID)
		case candidate.Follows && !candidate.FollowMuted:
			followers = append(followers, candidate.MemberID)
		}
	}
	return followers, replies
}

type RecordImportWrite struct {
	Event    NotificationEvent
	ImportID string
}

type SpaceAccessNotificationKind string

const (
	SpaceAccessReviewNotification   SpaceAccessNotificationKind = "space_access_review"
	SpaceAccessResultNotification   SpaceAccessNotificationKind = "space_access_result"
	ProjectAccessReviewNotification SpaceAccessNotificationKind = "project_access_review"
	ProjectAccessResultNotification SpaceAccessNotificationKind = "project_access_result"
)

type SpaceAccessNotificationWrite struct {
	TenantID, SpaceID, RequestID string
	Kind                         SpaceAccessNotificationKind
	Recipients                   []string
	OccurredAt                   time.Time
	// Project notices retain their own status so the inbox never reads project requests.
	ProjectID, ApplicantMemberID, Status string
	ProjectIDs                           []string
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
