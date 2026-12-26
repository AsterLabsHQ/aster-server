package model

import (
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// RecordPageQuery holds cursor pagination parameters for work-item lists.
type RecordPageQuery = viewsmodel.RecordPageQuery

func RecordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, errs.Invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func ValidatePositiveRevision(revision int64) error {
	if revision < 1 {
		return errs.Invalid("invalid_revision", "修订号须为正整数")
	}
	return nil
}

// Member identifies a tenant or project member in collaboration responses.
type Member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type RecordCommentQuery struct {
	RecordPageQuery
	ParentID string `json:"parentId,omitempty"`
	TopLevel bool   `json:"topLevel,omitempty"`
}

type RecordCommentFile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType"`
}

type RecordCommentReaction struct {
	Key         string   `json:"key"`
	Count       int      `json:"count"`
	ReactedByMe bool     `json:"reactedByMe"`
	MemberIDs   []string `json:"memberIds"`
}

type RecordComment struct {
	ID               string                  `json:"id"`
	RecordID         string                  `json:"recordId"`
	ParentCommentID  string                  `json:"parentCommentId,omitempty"`
	ReplyCount       *int                    `json:"replyCount,omitempty"`
	Deleted          bool                    `json:"deleted,omitempty"`
	Body             string                  `json:"body"`
	AuthorMemberID   string                  `json:"authorMemberId,omitempty"`
	MentionMemberIDs []string                `json:"mentionMemberIds"`
	Files            []RecordCommentFile     `json:"files"`
	Reactions        []RecordCommentReaction `json:"reactions"`
	Actions          []string                `json:"actions,omitempty"`
	LatestReplies    []RecordComment         `json:"latestReplies,omitempty"`
	Revision         int64                   `json:"revision"`
	CreatedAt        time.Time               `json:"createdAt"`
	UpdatedAt        time.Time               `json:"updatedAt"`
}

// RecordCommentPage is one cursor-paginated page of work-item comments.
type RecordCommentPage struct {
	Items      []RecordComment `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

// CreateRecordCommentInput carries the payload to create a work-item comment.
type CreateRecordCommentInput struct {
	Body             string   `json:"body"`
	ParentCommentID  string   `json:"parentCommentId,omitempty"`
	MentionMemberIDs []string `json:"mentionMemberIds,omitempty"`
	FileIDs          []string `json:"fileIds,omitempty"`
}

// UpdateRecordCommentInput carries the payload to update a work-item comment.
type UpdateRecordCommentInput struct {
	Body             string   `json:"body"`
	Revision         int64    `json:"revision"`
	MentionMemberIDs []string `json:"mentionMemberIds,omitzero"`
	FileIDs          []string `json:"fileIds,omitzero"`
}

// RecordCommentEventData carries the private comment coordinates. The removed
// targets are used only inside the write transaction to withdraw consultations.
type RecordCommentEventData struct {
	RecordID         string   `json:"recordId"`
	CommentID        string   `json:"commentId"`
	RemovedMemberIDs []string `json:"-"`
}

// RecordCommentMentionEventData is the payload attached to work_item.comment_mentioned events.
type RecordCommentMentionEventData struct {
	CommentID        string   `json:"commentId"`
	CommentRevision  int64    `json:"commentRevision"`
	MentionMemberIDs []string `json:"mentionMemberIds"`
	// A denied agent mention records a failed request without exposing the item.
	UnreadableMemberIDs []string `json:"-"`
}

// RecordFollower represents one active follower on a work item.
type RecordFollower struct {
	MemberID   string    `json:"memberId"`
	Name       string    `json:"name"`
	FollowedAt time.Time `json:"followedAt"`
}

// RecordFollowerPage is one cursor-paginated page of work-item followers.
type RecordFollowerPage struct {
	Items      []RecordFollower `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

// FollowedRecordQuery filters the caller's followed work items list.
type FollowedRecordQuery struct {
	RecordPageQuery
	ProjectID string `json:"projectId,omitempty"`
}

// FollowedRecord summarizes one work item followed by the caller.
type FollowedRecord struct {
	ProjectID      string     `json:"projectId"`
	ProjectName    string     `json:"projectName"`
	SpaceID        string     `json:"spaceId"`
	RecordID       string     `json:"recordId"`
	Title          string     `json:"title"`
	TypeID         string     `json:"typeId"`
	TypeName       string     `json:"typeName"`
	Status         string     `json:"status"`
	StatusName     string     `json:"statusName,omitempty"`
	StatusCategory string     `json:"statusCategory,omitempty"`
	StatusColor    string     `json:"statusColor,omitempty"`
	DisplayCode    string     `json:"displayCode,omitempty"`
	FollowedAt     time.Time  `json:"followedAt"`
	ArchivedAt     *time.Time `json:"archivedAt,omitempty"`
}

// FollowedRecordPage is one cursor-paginated page of followed work items.
type FollowedRecordPage struct {
	Items      []FollowedRecord `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

// WorkItemAttachment describes the immutable bytes mounted in an attachment field.
type WorkItemAttachment struct {
	ID        string `json:"id"`
	FileName  string `json:"fileName"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
}

// ProjectRoleDefaultBinding binds one configuration binding key to member IDs.
type ProjectRoleDefaultBinding struct {
	Key       string   `json:"key"`
	MemberIDs []string `json:"memberIds"`
}

// ProjectRoleDefaultBindings represents a project's role default bindings state.
type ProjectRoleDefaultBindings struct {
	Revision       int64                       `json:"revision"`
	ConfigRevision int64                       `json:"configRevision"`
	Keys           []string                    `json:"keys"`
	Bindings       []ProjectRoleDefaultBinding `json:"bindings"`
	Candidates     []Member                    `json:"candidates"`
}

// ReplaceProjectRoleDefaultBindingsInput replaces a project's role default bindings.
type ReplaceProjectRoleDefaultBindingsInput struct {
	ExpectedRevision       int64                       `json:"expectedRevision"`
	ExpectedConfigRevision *int64                      `json:"expectedConfigRevision,omitempty"`
	Bindings               []ProjectRoleDefaultBinding `json:"bindings"`
}

// ValidWorkItemID reports whether value is a canonical lowercase UUIDv7.
func ValidWorkItemID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}
