package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const MaxRecordCommentBodyBytes = 16000

type RecordComment struct {
	ID               string    `json:"id"`
	RecordID         string    `json:"recordId"`
	Body             string    `json:"body"`
	AuthorMemberID   string    `json:"authorMemberId,omitempty"`
	MentionMemberIDs []string  `json:"mentionMemberIds"`
	Revision         int64     `json:"revision"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

type RecordCommentPage struct {
	Items      []RecordComment `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

type CreateRecordCommentInput struct {
	Body             string   `json:"body"`
	MentionMemberIDs []string `json:"mentionMemberIds,omitempty"`
}

type UpdateRecordCommentInput struct {
	Body             string   `json:"body"`
	Revision         int64    `json:"revision"`
	MentionMemberIDs []string `json:"mentionMemberIds,omitzero"`
}

const recordCommentColumns = `id::text,record_id,body,COALESCE(author_member_id,''),revision,created_at,updated_at`

const recordCommentReadColumns = recordCommentColumns + `, COALESCE((
	SELECT jsonb_agg(mention.member_id ORDER BY mention.member_id COLLATE "C")
	FROM record_comment_mentions mention
	WHERE (mention.tenant_id,mention.project_id,mention.record_id,mention.comment_id)=
		(record_comments.tenant_id,record_comments.project_id,record_comments.record_id,record_comments.id)
		AND mention.removed_at IS NULL), '[]'::jsonb)`

// Write responses attach the desired mentions after applying the relation changes.
const recordCommentWriteColumns = recordCommentColumns + `, '[]'::jsonb`

func scanRecordComment(row scanner) (RecordComment, error) {
	var item RecordComment
	var mentions []byte
	if err := row.Scan(&item.ID, &item.RecordID, &item.Body, &item.AuthorMemberID, &item.Revision, &item.CreatedAt, &item.UpdatedAt, &mentions); err != nil {
		return item, err
	}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	return item, json.Unmarshal(mentions, &item.MentionMemberIDs)
}

func validRecordCommentID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func normalizeRecordCommentBody(value string) (string, error) {
	body := strings.TrimSpace(value)
	if body == "" || len(body) > MaxRecordCommentBodyBytes || !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return "", invalid("invalid_record_comment_body", "评论须包含正文，且最多 16000 个 UTF-8 字节")
	}
	return body, nil
}

func (s *Store) RecordComments(ctx context.Context, actor Principal, projectID, recordID string, input RecordPageQuery) (RecordCommentPage, error) {
	if actor.IsApplication() {
		return RecordCommentPage{}, applicationOperationForbidden()
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordCommentPage{}, err
	}
	scope := recordQueryChecksum([]byte(strings.Join([]string{"record_comments", actor.TenantID, projectID, recordID, actor.MemberID}, "\x00")))
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return RecordCommentPage{}, err
	}
	if position.ID != "" && !validRecordCommentID(position.ID) {
		return RecordCommentPage{}, invalid("invalid_cursor", "评论分页标识无效")
	}
	var page RecordCommentPage
	err = s.readRecordComments(ctx, actor, projectID, recordID, func(access recordAccess) error {
		items, err := queryRows(ctx, access.tx, scanRecordComment, `SELECT `+recordCommentReadColumns+` FROM record_comments
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND deleted_at IS NULL
			AND ($4::timestamptz IS NULL OR (created_at,id)<($4,NULLIF($5,'')::uuid))
			ORDER BY created_at DESC,record_comments.id DESC LIMIT $6`, actor.TenantID, projectID, recordID, position.At, position.ID, limit+1)
		if err != nil {
			return err
		}
		page.Items = sliceOrEmpty(items)
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			encoded, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.CreatedAt, ID: last.ID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
		}
		return nil
	})
	if err != nil {
		return RecordCommentPage{}, err
	}
	return page, nil
}

func (s *Store) RecordComment(ctx context.Context, actor Principal, projectID, recordID, commentID string) (RecordComment, error) {
	if !validRecordCommentID(commentID) {
		return RecordComment{}, invalid("invalid_identifier", "请选择有效的评论标识")
	}
	var result RecordComment
	err := s.readRecordComments(ctx, actor, projectID, recordID, func(access recordAccess) error {
		var err error
		result, err = access.findRecordComment(ctx, recordID, commentID)
		return err
	})
	if err != nil {
		return RecordComment{}, err
	}
	return result, nil
}

func (s *Store) readRecordComments(ctx context.Context, actor Principal, projectID, recordID string, read func(recordAccess) error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) || !configIdentifier.MatchString(recordID) {
		return invalid("invalid_identifier", "请选择有效的项目与工作项标识")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "comment.read")
	if err != nil {
		return err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return err
	}
	if err := read(access); err != nil {
		return err
	}
	return tx.Commit()
}

func (access recordAccess) findRecordComment(ctx context.Context, recordID, commentID string) (RecordComment, error) {
	item, err := scanRecordComment(access.tx.QueryRowContext(ctx, `SELECT `+recordCommentReadColumns+` FROM record_comments
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4::uuid) AND deleted_at IS NULL`, access.actor.TenantID, access.projectID, recordID, commentID))
	if errors.Is(err, sql.ErrNoRows) {
		return RecordComment{}, missing("record_comment_not_found", "评论不存在或无法访问")
	}
	return item, err
}
