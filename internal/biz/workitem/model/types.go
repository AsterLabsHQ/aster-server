package model

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

const (
	MaxRecordCommentBodyBytes = 16000
	MaxRecordCommentMentions  = 20
	MaxRecordCommentFiles     = 10
)

var configIdentifier = validate.ConfigIdentifierPattern

// RecordPageQuery holds cursor pagination parameters for work-item lists.
type RecordPageQuery = viewsmodel.RecordPageQuery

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

// ValidRecordCommentID reports whether value is a canonical lowercase non-nil UUID.
func ValidRecordCommentID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func ValidRecordCommentReactionKey(key string) bool {
	switch key {
	case "thumbs_up", "thumbs_down", "heart", "laugh", "celebrate", "confused", "eyes", "rocket":
		return true
	}
	return false
}

func ValidateRecordCommentFileIDs(ids []string) error {
	if !validUniqueIdentifiers(ids, MaxRecordCommentFiles) || slices.ContainsFunc(ids, func(id string) bool {
		return !platformid.IsValidUUIDv7(id)
	}) {
		return errs.Invalid("invalid_record_comment_files", "评论最多可添加 10 个不同的有效附件")
	}
	return nil
}

// ValidWorkItemID reports whether value is a canonical lowercase UUIDv7.
func ValidWorkItemID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}

// ValidateRecordCommentMentionIDs validates the shape of a set of mentions.
// The actual members and their read access are checked in the comment transaction.
func ValidateRecordCommentMentionIDs(memberID string, ids []string) error {
	if !validUniqueIdentifiers(ids, MaxRecordCommentMentions) || slices.Contains(ids, memberID) {
		return errs.Invalid("invalid_record_comment_mentions", "最多可提及 20 位不同成员，且不能提及自己")
	}
	return nil
}

func validUniqueIdentifiers(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
