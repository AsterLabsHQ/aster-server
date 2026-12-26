package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
)

type MemberNotificationReadSnapshot struct {
	ID         string `json:"id"`
	MergeCount int    `json:"mergeCount"`
}

type MemberNotification struct {
	ID           string                   `json:"id"`
	Kind         string                   `json:"kind"`
	SpaceID      string                   `json:"spaceId,omitempty"`
	RequestID    string                   `json:"requestId,omitempty"`
	Status       string                   `json:"status,omitempty"`
	ProjectID    string                   `json:"projectId,omitempty"`
	RecordID     string                   `json:"recordId,omitempty"`
	RunID        string                   `json:"runId,omitempty"`
	ActivitySeq  int64                    `json:"activitySeq,omitempty"`
	ImportID     string                   `json:"importId,omitempty"`
	EventType    string                   `json:"eventType,omitempty"`
	Content      *Content                 `json:"content,omitempty"`
	TriggerActor *MemberNotificationActor `json:"triggerActor,omitempty"`
	SourceRule   *MemberNotificationRule  `json:"sourceRule,omitempty"`
	Actionable   bool                     `json:"actionable"`
	CreatedAt    time.Time                `json:"createdAt"`
	LatestAt     time.Time                `json:"latestAt"`
	MergeCount   int                      `json:"mergeCount"`
	ReadAt       *time.Time               `json:"readAt,omitempty"`
}

type MemberNotificationQuery struct {
	UnreadOnly bool
	Limit      int
	Cursor     string
	ProjectID  string
	Kind       string
}

type MemberNotificationPage struct {
	Items       []MemberNotification `json:"items"`
	NextCursor  string               `json:"nextCursor,omitempty"`
	UnreadCount int64                `json:"unreadCount"`
}

type MemberNotificationActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type MemberNotificationRule struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

type NotificationAction struct {
	Action       string             `json:"action"`
	NodeID       string             `json:"nodeId"`
	Attempt      int                `json:"attempt"`
	Revision     RecordNodeRevision `json:"revision"`
	TargetNodeID string             `json:"targetNodeId,omitempty"`
	Token        string             `json:"token"`
	ExpiresAt    time.Time          `json:"expiresAt"`
}

// RecordNodeRevision is opaque and bound to one admitted node operation.
type RecordNodeRevision string

func (revision RecordNodeRevision) Valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

// FieldProjection is a live work item field and its read decision in the inbox transaction.
type FieldProjection struct {
	ProjectID, RecordID, TypeID, FieldID, Kind string
	Admin, Readable                            bool
	Formula, Value                             json.RawMessage
}

type NodeActionCandidate struct {
	NotificationID, ProjectID, RecordID, Role, NodeID string
	Attempt                                           int
	Seed                                              []byte
}

const (
	CommentMentionKind       = "comment_mention"
	CommentReplyKind         = "comment_reply"
	NodeConsentRevokedKind   = "node_consent_revoked"
	AgentQuestionKind        = "agent_question"
	AgentCompletedKind       = "agent_completed"
	AgentFailedKind          = "agent_failed"
	WorkItemAssignedKind     = "work_item_assigned"
	WorkItemNodeAssignedKind = "work_item_node_assigned"
	WorkItemDueKind          = "work_item_due"
)

// MemberNotificationKinds lists every kind that the inbox can return.
func MemberNotificationKinds() []string {
	return []string{"space_access_review", "space_access_result", "automation_work_item", "followed_work_item", CommentMentionKind, CommentReplyKind,
		"metric_digest", "review_issue", "record_import_completed", NodeConsentRevokedKind, AgentQuestionKind, AgentCompletedKind, AgentFailedKind,
		WorkItemAssignedKind, WorkItemNodeAssignedKind, WorkItemDueKind, string(ProjectAccessReviewNotification), string(ProjectAccessResultNotification)}
}

func ValidMemberNotificationKind(kind string) bool {
	return slices.Contains(MemberNotificationKinds(), kind)
}
