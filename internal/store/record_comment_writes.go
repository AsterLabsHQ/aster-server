package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

const createRecordCommentOperation = "create_record_comment"

func (s *Store) CreateRecordComment(ctx context.Context, actor Principal, projectID, recordID string,
	input CreateRecordCommentInput, idempotencyKey string,
) (RecordComment, error) {
	body, err := normalizeRecordCommentBody(input.Body)
	if err != nil {
		return RecordComment{}, err
	}
	mentions, err := normalizeRecordCommentMentionIDs(actor.MemberID, input.MentionMemberIDs)
	if err != nil {
		return RecordComment{}, err
	}
	if idempotencyKey != "" && !configIdentifier.MatchString(idempotencyKey) {
		return RecordComment{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	digest := sha256.Sum256([]byte(recordID + "\x00" + body + "\x00" + strings.Join(mentions, "\x00")))
	var result RecordComment
	err = s.writeRecordComment(ctx, actor, projectID, recordID, func(access recordAccess) error {
		tx := access.tx
		if idempotencyKey != "" {
			var hash []byte
			var commentID string
			err := tx.QueryRowContext(ctx, `SELECT request_hash,response->>'commentId' FROM idempotency_keys
				WHERE (tenant_id,project_id,member_id,operation,key,record_id)=($1,$2,$3,$4,$5,$6::uuid)`,
				actor.TenantID, projectID, actor.MemberID, createRecordCommentOperation, idempotencyKey, recordID).Scan(&hash, &commentID)
			if err == nil {
				if !bytes.Equal(hash, digest[:]) {
					return conflict("idempotency_conflict", "该幂等键已用于不同的请求")
				}
				result, err = access.findRecordComment(ctx, recordID, commentID)
				return err
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if err := access.requireRecordCommentMentionTargets(ctx, recordID, mentions); err != nil {
			return err
		}
		var err error
		result, err = scanRecordComment(tx.QueryRowContext(ctx, `INSERT INTO record_comments
			(tenant_id,project_id,record_id,author_member_id,body)
			VALUES ($1,$2,$3::uuid,$4,$5)
			RETURNING `+recordCommentWriteColumns, actor.TenantID, projectID, recordID, actor.MemberID, body))
		if err != nil {
			return err
		}
		if err := syncRecordCommentSearchDocument(ctx, tx, actor.TenantID, projectID, result); err != nil {
			return err
		}
		result.MentionMemberIDs = sliceOrEmpty(mentions)
		mentionEvent, err := access.saveRecordCommentMentions(ctx, nil, result)
		if err != nil {
			return err
		}
		if err := access.appendRecordCommentEvent(ctx, recordCommentCreatedEvent, result); err != nil {
			return err
		}
		if err := access.appendRecordCommentMentionEvent(ctx, recordID, mentionEvent); err != nil {
			return err
		}
		if idempotencyKey != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
				(tenant_id,project_id,member_id,operation,key,record_id,request_hash,response)
				VALUES ($1,$2,$3,$4,$5,$6::uuid,$7,jsonb_build_object('commentId',$8::text))`,
				actor.TenantID, projectID, actor.MemberID, createRecordCommentOperation, idempotencyKey, recordID, digest[:], result.ID)
		}
		return err
	})
	if err != nil {
		return RecordComment{}, err
	}
	return result, nil
}

func (s *Store) UpdateRecordComment(ctx context.Context, actor Principal, projectID, recordID, commentID string,
	input UpdateRecordCommentInput,
) (RecordComment, error) {
	body, err := normalizeRecordCommentBody(input.Body)
	if err != nil {
		return RecordComment{}, err
	}
	mentions, err := normalizeRecordCommentMentionIDs(actor.MemberID, input.MentionMemberIDs)
	if err != nil {
		return RecordComment{}, err
	}
	var result RecordComment
	err = s.changeRecordComment(ctx, actor, projectID, recordID, commentID, input.Revision, false,
		func(access recordAccess, current RecordComment) error {
			result = current
			desired := current.MentionMemberIDs
			if mentions != nil {
				if err := access.requireRecordCommentMentionTargets(ctx, recordID, mentions); err != nil {
					return err
				}
				desired = mentions
			}
			if current.Body == body && slices.Equal(current.MentionMemberIDs, desired) {
				return nil
			}
			var err error
			result, err = scanRecordComment(access.tx.QueryRowContext(ctx, `UPDATE record_comments
				SET body=$6,revision=revision+1,updated_at=GREATEST(updated_at,statement_timestamp())
				WHERE (tenant_id,project_id,record_id,id,revision)=($1,$2,$3,$4::uuid,$5) AND deleted_at IS NULL
				RETURNING `+recordCommentWriteColumns, actor.TenantID, projectID, recordID, commentID, input.Revision, body))
			if errors.Is(err, sql.ErrNoRows) {
				return staleRecordCommentRevision()
			}
			if err != nil {
				return err
			}
			if current.Body != result.Body {
				if err := syncRecordCommentSearchDocument(ctx, access.tx, actor.TenantID, projectID, result); err != nil {
					return err
				}
			}
			result.MentionMemberIDs = desired
			mentionEvent, err := access.saveRecordCommentMentions(ctx, current.MentionMemberIDs, result)
			if err != nil {
				return err
			}
			if err := access.appendRecordCommentEvent(ctx, "work_item.comment_updated", result); err != nil {
				return err
			}
			return access.appendRecordCommentMentionEvent(ctx, recordID, mentionEvent)
		})
	if err != nil {
		return RecordComment{}, err
	}
	return result, nil
}

func (s *Store) DeleteRecordComment(ctx context.Context, actor Principal, projectID, recordID, commentID string, revision int64) error {
	return s.changeRecordComment(ctx, actor, projectID, recordID, commentID, revision, true,
		func(access recordAccess, current RecordComment) error {
			err := access.tx.QueryRowContext(ctx, `UPDATE record_comments
				SET deleted_at=GREATEST(updated_at,statement_timestamp()),deleted_by_member_id=$6,revision=revision+1,
					updated_at=GREATEST(updated_at,statement_timestamp())
				WHERE (tenant_id,project_id,record_id,id,revision)=($1,$2,$3,$4::uuid,$5) AND deleted_at IS NULL RETURNING revision`,
				actor.TenantID, projectID, recordID, commentID, revision, actor.MemberID).Scan(&current.Revision)
			if errors.Is(err, sql.ErrNoRows) {
				return staleRecordCommentRevision()
			}
			if err != nil {
				return err
			}
			key := recordSearchKey(actor.TenantID, projectID, recordID, "comment", commentID)
			if err := upsertSearchDocument(ctx, access.tx, key, "", false); err != nil {
				return err
			}
			return access.appendRecordCommentEvent(ctx, "work_item.comment_deleted", current)
		})
}

func (s *Store) changeRecordComment(ctx context.Context, actor Principal, projectID, recordID, commentID string, revision int64,
	deleting bool, change func(recordAccess, RecordComment) error,
) error {
	if !validRecordCommentID(commentID) {
		return invalid("invalid_identifier", "请选择有效的评论标识")
	}
	if revision < 1 {
		return invalid("invalid_revision", "请提供有效的评论修订号")
	}
	return s.writeRecordComment(ctx, actor, projectID, recordID, func(access recordAccess) error {
		current, err := access.findRecordComment(ctx, recordID, commentID)
		if err != nil {
			return err
		}
		if current.AuthorMemberID != actor.MemberID && !(deleting && access.admin) {
			return &Error{Code: "record_comment_forbidden", Message: "当前成员没有操作此评论的权限", Status: 403}
		}
		if current.Revision != revision {
			return staleRecordCommentRevision()
		}
		return change(access, current)
	})
}

func (s *Store) writeRecordComment(ctx context.Context, actor Principal, projectID, recordID string, write func(recordAccess) error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) || !configIdentifier.MatchString(recordID) {
		return invalid("invalid_identifier", "请选择有效的项目与工作项标识")
	}
	return s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		scope, err := recordAuthorizationContext(tx, actor, projectID, "comment.write")
		if err != nil {
			return err
		}
		access, err := loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		var archived bool
		if err := tx.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			actor.TenantID, projectID, recordID).Scan(&archived); err != nil {
			return err
		}
		if archived {
			return conflict("record_archived", "已归档的工作项仅可查看评论")
		}
		return write(access)
	})
}

func (access recordAccess) appendRecordCommentEvent(ctx context.Context, kind string, item RecordComment) error {
	resource := eventResource{Type: "record_comment", ID: item.ID, Revision: item.Revision}
	return appendEvent(ctx, access.tx, access.actor, access.projectID, kind, resource,
		map[string]string{"recordId": item.RecordID, "commentId": item.ID})
}

func staleRecordCommentRevision() error {
	return conflict("stale_revision", "评论已更新，请刷新后重试")
}
