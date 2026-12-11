package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/eventkit"
)

const (
	createRecordCommentOperation = "create_record_comment"
	recordCommentCreatedEvent    = "work_item.comment_created"
	recordCommentUpdatedEvent    = "work_item.comment_updated"
	recordCommentDeletedEvent    = "work_item.comment_deleted"
)

type recordCommentCreateReceipt struct {
	CommentID string `json:"commentId"`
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

func normalizeRecordCommentBody(value string) (string, error) {
	body := strings.TrimSpace(value)
	if body == "" || len(body) > MaxRecordCommentBodyBytes || !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return "", invalid("invalid_record_comment_body", "评论须包含正文，且最多 16000 个 UTF-8 字节")
	}
	return body, nil
}

func normalizeRecordCommentMentionIDs(memberID string, ids []string) ([]string, error) {
	if err := ValidateRecordCommentMentionIDs(memberID, ids); err != nil {
		return nil, err
	}
	order := slices.Clone(ids)
	slices.Sort(order)
	return order, nil
}

// RecordComments returns one reverse-chronological page of comments on recordID.
func (s *Service) RecordComments(ctx context.Context, actor Actor, projectID, recordID string, input RecordPageQuery) (RecordCommentPage, error) {
	if actor.IsApplication() {
		return RecordCommentPage{}, applicationOperationForbidden()
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordCommentPage{}, err
	}
	scope := recordQueryChecksum([]byte(strings.Join([]string{"record_comments", actor.TenantID(), projectID, recordID, actor.MemberID()}, "\x00")))
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return RecordCommentPage{}, err
	}
	if position.ID != "" && !ValidRecordCommentID(position.ID) {
		return RecordCommentPage{}, invalid("invalid_cursor", "评论分页标识无效")
	}
	var page RecordCommentPage
	err = s.readRecordComments(ctx, actor, projectID, recordID, func(access recordAccess) error {
		rows, err := access.tx.QueryContext(ctx, `SELECT `+recordCommentReadColumns+` FROM record_comments
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND deleted_at IS NULL
			AND ($4::timestamptz IS NULL OR (created_at,id)<($4,NULLIF($5,'')::uuid))
			ORDER BY created_at DESC,record_comments.id DESC LIMIT $6`,
			actor.TenantID(), projectID, recordID, position.At, position.ID, limit+1)
		items, err := scanRows(rows, err, scanRecordComment)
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

// RecordComment returns one non-deleted comment on recordID.
func (s *Service) RecordComment(ctx context.Context, actor Actor, projectID, recordID, commentID string) (RecordComment, error) {
	if !ValidRecordCommentID(commentID) {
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

func (s *Service) readRecordComments(ctx context.Context, actor Actor, projectID, recordID string, read func(recordAccess) error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) || !configIdentifier.MatchString(recordID) {
		return invalid("invalid_identifier", "请选择有效的项目与工作项标识")
	}
	return s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "comment.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		return read(access)
	})
}

func (access recordAccess) findRecordComment(ctx context.Context, recordID, commentID string) (RecordComment, error) {
	item, err := scanRecordComment(access.tx.QueryRowContext(ctx, `SELECT `+recordCommentReadColumns+` FROM record_comments
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4::uuid) AND deleted_at IS NULL`,
		access.actor.TenantID(), access.projectID, recordID, commentID))
	if errors.Is(err, sql.ErrNoRows) {
		return RecordComment{}, missing("record_comment_not_found", "评论不存在或无法访问")
	}
	return item, err
}

// CreateRecordComment creates a work-item comment with transactional
// idempotency replay, @-mention validation, search indexing, and event emission.
func (s *Service) CreateRecordComment(ctx context.Context, actor Actor, projectID, recordID string,
	input CreateRecordCommentInput, idempotencyKey string,
) (RecordComment, error) {
	body, err := normalizeRecordCommentBody(input.Body)
	if err != nil {
		return RecordComment{}, err
	}
	mentions, err := normalizeRecordCommentMentionIDs(actor.MemberID(), input.MentionMemberIDs)
	if err != nil {
		return RecordComment{}, err
	}
	if idempotencyKey != "" && !configIdentifier.MatchString(idempotencyKey) {
		return RecordComment{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	digest := sha256.Sum256([]byte(recordID + "\x00" + body + "\x00" + strings.Join(mentions, "\x00")))
	receiptScope := newIdempotencyReceiptScope(actor, projectID, createRecordCommentOperation, idempotencyKey)
	receiptScope.recordID = recordID
	var result RecordComment
	err = s.writeRecordComment(ctx, actor, projectID, recordID, func(access recordAccess) error {
		tx := access.tx
		if idempotencyKey != "" {
			receipt, err := lookupIdempotencyReceipt(ctx, tx, receiptScope)
			if err != nil {
				return err
			}
			if receipt != nil {
				if err := receipt.requireHash(digest, idempotencyConflictMessage); err != nil {
					return err
				}
				var previous recordCommentCreateReceipt
				if err := json.Unmarshal(receipt.response, &previous); err != nil {
					return err
				}
				result, err = access.findRecordComment(ctx, recordID, previous.CommentID)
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
			RETURNING `+recordCommentWriteColumns, actor.TenantID(), projectID, recordID, actor.MemberID(), body))
		if err != nil {
			return err
		}
		if err := s.syncRecordCommentSearchDocument(ctx, tx, actor.TenantID(), projectID, result); err != nil {
			return err
		}
		result.MentionMemberIDs = sliceOrEmpty(mentions)
		mentionEvent, err := access.saveRecordCommentMentions(ctx, nil, result)
		if err != nil {
			return err
		}
		if err := s.appendRecordCommentEvent(ctx, access, recordCommentCreatedEvent, result); err != nil {
			return err
		}
		if err := s.appendRecordCommentMentionEvent(ctx, access, recordID, mentionEvent); err != nil {
			return err
		}
		if idempotencyKey != "" {
			return saveIdempotencyReceipt(ctx, tx, receiptScope, digest, recordCommentCreateReceipt{CommentID: result.ID})
		}
		return nil
	})
	if err != nil {
		return RecordComment{}, err
	}
	return result, nil
}

// UpdateRecordComment updates a comment's body and/or @-mentions under optimistic revision concurrency.
func (s *Service) UpdateRecordComment(ctx context.Context, actor Actor, projectID, recordID, commentID string,
	input UpdateRecordCommentInput,
) (RecordComment, error) {
	body, err := normalizeRecordCommentBody(input.Body)
	if err != nil {
		return RecordComment{}, err
	}
	mentions, err := normalizeRecordCommentMentionIDs(actor.MemberID(), input.MentionMemberIDs)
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
				RETURNING `+recordCommentWriteColumns, actor.TenantID(), projectID, recordID, commentID, input.Revision, body))
			if errors.Is(err, sql.ErrNoRows) {
				return staleRecordCommentRevision()
			}
			if err != nil {
				return err
			}
			if current.Body != result.Body {
				if err := s.syncRecordCommentSearchDocument(ctx, access.tx, actor.TenantID(), projectID, result); err != nil {
					return err
				}
			}
			result.MentionMemberIDs = desired
			mentionEvent, err := access.saveRecordCommentMentions(ctx, current.MentionMemberIDs, result)
			if err != nil {
				return err
			}
			if err := s.appendRecordCommentEvent(ctx, access, recordCommentUpdatedEvent, result); err != nil {
				return err
			}
			return s.appendRecordCommentMentionEvent(ctx, access, recordID, mentionEvent)
		})
	if err != nil {
		return RecordComment{}, err
	}
	return result, nil
}

// DeleteRecordComment soft-deletes a comment, removes its search index fragment, and records the audit event.
func (s *Service) DeleteRecordComment(ctx context.Context, actor Actor, projectID, recordID, commentID string, revision int64) error {
	return s.changeRecordComment(ctx, actor, projectID, recordID, commentID, revision, true,
		func(access recordAccess, current RecordComment) error {
			err := access.tx.QueryRowContext(ctx, `UPDATE record_comments
				SET deleted_at=GREATEST(updated_at,statement_timestamp()),deleted_by_member_id=$6,revision=revision+1,
					updated_at=GREATEST(updated_at,statement_timestamp())
				WHERE (tenant_id,project_id,record_id,id,revision)=($1,$2,$3,$4::uuid,$5) AND deleted_at IS NULL RETURNING revision`,
				actor.TenantID(), projectID, recordID, commentID, revision, actor.MemberID()).Scan(&current.Revision)
			if errors.Is(err, sql.ErrNoRows) {
				return staleRecordCommentRevision()
			}
			if err != nil {
				return err
			}
			if err := s.removeRecordCommentSearchDocument(ctx, access.tx, actor.TenantID(), projectID, recordID, commentID); err != nil {
				return err
			}
			return s.appendRecordCommentEvent(ctx, access, recordCommentDeletedEvent, current)
		})
}

func (s *Service) changeRecordComment(ctx context.Context, actor Actor, projectID, recordID, commentID string, revision int64,
	deleting bool, change func(recordAccess, RecordComment) error,
) error {
	if !ValidRecordCommentID(commentID) {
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
		if current.AuthorMemberID != actor.MemberID() && !(deleting && access.admin) {
			return forbidden("record_comment_forbidden", "当前成员没有操作此评论的权限")
		}
		if current.Revision != revision {
			return staleRecordCommentRevision()
		}
		return change(access, current)
	})
}

func (s *Service) writeRecordComment(ctx context.Context, actor Actor, projectID, recordID string, write func(recordAccess) error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) || !configIdentifier.MatchString(recordID) {
		return invalid("invalid_identifier", "请选择有效的项目与工作项标识")
	}
	return s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		scope, err := recordAuthorizationContext(tx, actor, projectID, "comment.write")
		if err != nil {
			return err
		}
		access, err := loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
		if err != nil {
			return err
		}
		if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		var archived bool
		if err := tx.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			actor.TenantID(), projectID, recordID).Scan(&archived); err != nil {
			return err
		}
		if archived {
			return conflict("record_archived", "已归档的工作项仅可查看评论")
		}
		return write(access)
	})
}

func (access recordAccess) requireRecordCommentMentionTargets(ctx context.Context, recordID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	// The author can read this item, but other project members may have
	// different roles or audience grants. Lock the relevant policy groups once.
	var groups []byte
	if err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`)
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID(), access.projectID, recordID).Scan(&groups); err != nil {
		return err
	}
	var groupIDs []string
	if err := json.Unmarshal(groups, &groupIDs); err != nil {
		return err
	}
	if err := access.lockRecordVisibilityGroups(ctx, groupIDs); err != nil {
		return err
	}
	var allowed int
	err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM records item
		JOIN project_members membership ON (membership.tenant_id,membership.project_id)=(item.tenant_id,item.project_id)
		JOIN tenant_members member ON (member.tenant_id,member.id)=(membership.tenant_id,membership.member_id)
		LEFT JOIN users account ON account.id=member.user_id
		WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3) AND membership.member_id=ANY($4::text[])
			AND member.disabled_at IS NULL AND (member.user_id IS NULL OR account.status='active')
			AND `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("member.id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted),
		access.actor.TenantID(), access.projectID, recordID, ids).Scan(&allowed)
	if err == nil && allowed != len(ids) {
		return invalid("invalid_record_comment_mentions", "被提及的人须为能够读取此工作项的有效项目成员")
	}
	return err
}

func (access recordAccess) saveRecordCommentMentions(ctx context.Context, previous []string, item RecordComment) (RecordCommentMentionEventData, error) {
	var event RecordCommentMentionEventData
	desired := item.MentionMemberIDs
	if slices.Equal(previous, desired) {
		return event, nil
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	_, err := tx.ExecContext(ctx, `UPDATE record_comment_mentions
		SET removed_at=CASE WHEN member_id=ANY($5::text[]) THEN NULL ELSE GREATEST(first_mentioned_at,statement_timestamp()) END
		WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4)
			AND (removed_at IS NULL) IS DISTINCT FROM (member_id=ANY($5::text[]))`,
		tenantID, projectID, item.RecordID, item.ID, desired)
	if err != nil {
		return event, err
	}
	added := slices.DeleteFunc(slices.Clone(desired), func(id string) bool { return slices.Contains(previous, id) })
	if len(added) == 0 {
		return event, nil
	}
	// Keep the original provenance when a member is added back to the list.
	_, err = tx.ExecContext(ctx, `INSERT INTO record_comment_mentions
		(tenant_id,project_id,record_id,comment_id,member_id,first_mentioned_revision)
		SELECT $1,$2,$3,$4,member_id,$6 FROM unnest($5::text[]) AS input(member_id)
		ON CONFLICT (tenant_id,project_id,record_id,comment_id,member_id) DO NOTHING`,
		tenantID, projectID, item.RecordID, item.ID, added, item.Revision)
	if err != nil {
		return event, err
	}
	return RecordCommentMentionEventData{
		CommentID: item.ID, CommentRevision: item.Revision, MentionMemberIDs: added,
	}, nil
}

func (s *Service) appendRecordCommentEvent(ctx context.Context, access recordAccess, kind string, item RecordComment) error {
	resource := ProjectEventResource{Type: "record_comment", ID: item.ID, Revision: item.Revision}
	return s.appendProjectEvent(ctx, access.tx, access.actor, access.projectID, kind, resource,
		map[string]string{"recordId": item.RecordID, "commentId": item.ID})
}

func (s *Service) appendRecordCommentMentionEvent(ctx context.Context, access recordAccess, recordID string, data RecordCommentMentionEventData) error {
	if len(data.MentionMemberIDs) == 0 {
		return nil
	}
	resource := ProjectEventResource{Type: "work_item", ID: recordID}
	if err := access.tx.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, recordID).Scan(&resource.Revision); err != nil {
		return err
	}
	return s.appendProjectEvent(ctx, access.tx, access.actor, access.projectID, eventkit.RecordCommentMentionedEvent, resource, data)
}

func staleRecordCommentRevision() error {
	return conflict("stale_revision", "评论已更新，请刷新后重试")
}
