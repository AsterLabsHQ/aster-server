// Package workitem implements the workitem bounded context, owning
// record_comments, record_comment_mentions, record_followers,
// project_attachments, project_role_default_binding_members,
// project_role_default_binding_revisions, and idempotency_keys.
package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/workitemkit"
)

const (
	MaxRecordCommentBodyBytes  = workitemkit.MaxRecordCommentBodyBytes
	MaxRecordCommentMentions   = workitemkit.MaxRecordCommentMentions
	MaxWorkItemAttachmentBytes = workitemkit.MaxWorkItemAttachmentBytes
)

type (
	Actor                                  = workitemkit.Actor
	RecordPageQuery                        = workitemkit.RecordPageQuery
	Member                                 = workitemkit.Member
	RecordComment                          = workitemkit.RecordComment
	RecordCommentPage                      = workitemkit.RecordCommentPage
	CreateRecordCommentInput               = workitemkit.CreateRecordCommentInput
	UpdateRecordCommentInput               = workitemkit.UpdateRecordCommentInput
	RecordCommentMentionEventData          = workitemkit.RecordCommentMentionEventData
	RecordFollower                         = workitemkit.RecordFollower
	RecordFollowerPage                     = workitemkit.RecordFollowerPage
	FollowedRecordQuery                    = workitemkit.FollowedRecordQuery
	FollowedRecord                         = workitemkit.FollowedRecord
	FollowedRecordPage                     = workitemkit.FollowedRecordPage
	WorkItemAttachment                     = workitemkit.WorkItemAttachment
	ProjectRoleDefaultBinding              = workitemkit.ProjectRoleDefaultBinding
	ProjectRoleDefaultBindings             = workitemkit.ProjectRoleDefaultBindings
	ReplaceProjectRoleDefaultBindingsInput = workitemkit.ReplaceProjectRoleDefaultBindingsInput
	ProjectEventResource                   = workitemkit.ProjectEventResource
	ProjectEventWriter                     = workitemkit.ProjectEventWriter
	ProjectEventWriterFunc                 = workitemkit.ProjectEventWriterFunc
)

var (
	ValidRecordCommentID            = workitemkit.ValidRecordCommentID
	ValidWorkItemID                 = workitemkit.ValidWorkItemID
	ValidateRecordCommentMentionIDs = workitemkit.ValidateRecordCommentMentionIDs
)

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

type scanner = platformdb.RowScanner

// Option configures optional dependencies on a workitem Service.
type Option func(*Service)

// WithSearchWriter connects comment create/update/delete indexing directly to domain/search.
func WithSearchWriter(writer searchkit.Writer) Option {
	return func(s *Service) { s.searchWriter = writer }
}

// WithProjectEvents connects project-scoped audit, outbox, and follower/mention
// notification side effects inside the caller's write transaction.
func WithProjectEvents(writer workitemkit.ProjectEventWriter) Option {
	return func(s *Service) { s.projectEvents = writer }
}

// Service owns work-item collaboration (comments, @-mentions, followers),
// project attachments, and project role default bindings.
type Service struct {
	tx            *platformdb.TxManager
	searchWriter  searchkit.Writer
	projectEvents workitemkit.ProjectEventWriter
}

// NewService constructs a workitem Service backed by tx and options.
func NewService(tx *platformdb.TxManager, opts ...Option) *Service {
	svc := &Service{tx: tx}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// Writer returns the transaction-bound write contracts owned by workitem for
// injection into legacy Store and cross-domain collaborators.
func Writer() workitemkit.Writer {
	return workitemkit.Writer{
		AttachmentClaims:    attachmentClaimWriter{},
		RoleDefaultBindings: roleDefaultBindingsWriter{},
	}
}

// ProjectRoleDefaultCollaborator returns the definition publication collaborator
// that validates and prunes work-item project role default bindings.
func ProjectRoleDefaultCollaborator() configmodel.ProjectRoleDefaultCollaborator {
	return roleDefaultBindingsWriter{}
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error {
	if s.projectEvents == nil {
		return nil
	}
	return s.projectEvents.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resource, data)
}

func (s *Service) syncRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID string, comment RecordComment) error {
	if s.searchWriter == nil {
		return nil
	}
	return s.searchWriter.SyncRecordComment(ctx, tx, tenantID, projectID, searchkit.RecordCommentInput{
		RecordID:  comment.RecordID,
		CommentID: comment.ID,
		Body:      comment.Body,
	})
}

func (s *Service) removeRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, commentID string) error {
	if s.searchWriter == nil {
		return nil
	}
	return s.searchWriter.SyncRecordComment(ctx, tx, tenantID, projectID, searchkit.RecordCommentInput{
		RecordID:  recordID,
		CommentID: commentID,
		Body:      "",
	})
}

func invalid(code, message string) error   { return errs.Invalid(code, message) }
func missing(code, message string) error   { return errs.NotFound(code, message) }
func conflict(code, message string) error  { return errs.Conflict(code, message) }
func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func applicationOperationForbidden() error {
	return forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func invalidApplicationToken() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func invisibleRecord() error {
	return missing("record_not_found", "工作项不存在或无法访问")
}

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func recordQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

type recordHistoryPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func decodeRecordHistoryPosition(cursor, scope string) (recordHistoryPosition, error) {
	if cursor == "" {
		return recordHistoryPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "工作项动态分页标识无效")
	if len(cursor) > 512 {
		return recordHistoryPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return recordHistoryPosition{}, invalidCursor
	}
	var position recordHistoryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!configIdentifier.MatchString(position.ID) {
		return recordHistoryPosition{}, invalidCursor
	}
	return position, nil
}

func myWorkPosition(cursor string) (string, string, error) {
	if cursor == "" {
		return "", "", nil
	}
	if len(cursor) > 512 {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	var position []string
	if err := json.Unmarshal(raw, &position); err != nil || len(position) != 2 ||
		!configIdentifier.MatchString(position[0]) || !ValidWorkItemID(position[1]) {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	return position[0], position[1], nil
}

func scanRows[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scan)
}
