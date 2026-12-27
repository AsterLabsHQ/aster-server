package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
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

const recordCommentColumns = `id::text,record_id,COALESCE(parent_comment_id::text,''),deleted_at IS NOT NULL,
	CASE WHEN deleted_at IS NULL THEN body ELSE '' END,
	CASE WHEN deleted_at IS NULL THEN COALESCE(author_member_id,'') ELSE '' END,
	revision,created_at,updated_at`

const recordCommentReadColumns = recordCommentColumns + `, COALESCE((
	SELECT jsonb_agg(mention.member_id ORDER BY mention.member_id COLLATE "C")
	FROM record_comment_mentions mention
	WHERE (mention.tenant_id,mention.project_id,mention.record_id,mention.comment_id)=
		(record_comments.tenant_id,record_comments.project_id,record_comments.record_id,record_comments.id)
		AND record_comments.deleted_at IS NULL AND mention.removed_at IS NULL), '[]'::jsonb)`

// Write responses attach the desired mentions after applying the relation changes.
const recordCommentWriteColumns = recordCommentColumns + `, '[]'::jsonb`

func scanRecordComment(row scanner) (workitembiz.RecordComment, error) {
	var item workitembiz.RecordComment
	var mentions []byte
	if err := row.Scan(&item.ID, &item.RecordID, &item.ParentCommentID, &item.Deleted, &item.Body, &item.AuthorMemberID,
		&item.Revision, &item.CreatedAt, &item.UpdatedAt, &mentions); err != nil {
		return item, err
	}
	if item.ParentCommentID == "" {
		item.ReplyCount = new(int)
	}
	item.Files = []workitembiz.RecordCommentFile{}
	item.Reactions = []workitembiz.RecordCommentReaction{}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	err := json.Unmarshal(mentions, &item.MentionMemberIDs)
	return item, err
}

// RecordComments returns one reverse-chronological page of comments on recordID.
func (s *Service) RecordComments(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordPageQuery) (workitembiz.RecordCommentPage, error) {
	return s.QueryRecordComments(ctx, actor, projectID, recordID, workitembiz.RecordCommentQuery{RecordPageQuery: input})
}

func (s *Service) QueryRecordComments(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordCommentQuery) (workitembiz.RecordCommentPage, error) {
	if actor.IsApplication() {
		return workitembiz.RecordCommentPage{}, applicationOperationForbidden()
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.RecordCommentPage{}, err
	}
	// Existing flat cursors must survive a rolling deployment.
	parts := []string{"record_comments", actor.TenantID(), projectID, recordID, actor.MemberID()}
	if input.ParentID != "" {
		if err := workitemmodel.ValidateCommentParent(input.ParentID, input.TopLevel); err != nil {
			return workitembiz.RecordCommentPage{}, err
		}
		parts = append(parts, "replies", input.ParentID)
	} else if input.TopLevel {
		parts = append(parts, "roots")
	}
	scope := recordQueryChecksum([]byte(strings.Join(parts, "\x00")))
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return workitembiz.RecordCommentPage{}, err
	}
	if position.ID != "" && !workitembiz.ValidRecordCommentID(position.ID) {
		return workitembiz.RecordCommentPage{}, invalid("invalid_cursor", "评论分页标识无效")
	}
	var page workitembiz.RecordCommentPage
	err = s.readRecordComments(ctx, actor, projectID, recordID, func(access recordAccess) error {
		var rows *sql.Rows
		var err error
		if input.ParentID != "" {
			rows, err = access.tx.QueryContext(ctx, `SELECT `+recordCommentReadColumns+` FROM record_comments
				WHERE (tenant_id,project_id,record_id,parent_comment_id)=($1,$2,$3,$7::uuid) AND deleted_at IS NULL
				AND ($4::timestamptz IS NULL OR (created_at,id)>($4,NULLIF($5,'')::uuid))
				ORDER BY created_at,record_comments.id LIMIT $6`,
				actor.TenantID(), projectID, recordID, position.At, position.ID, limit+1, input.ParentID)
		} else {
			rows, err = access.tx.QueryContext(ctx, `SELECT `+recordCommentReadColumns+` FROM record_comments
				WHERE (tenant_id,project_id,record_id)=($1,$2,$3)
				AND (NOT $7::boolean OR parent_comment_id IS NULL)
				AND (deleted_at IS NULL OR (parent_comment_id IS NULL AND EXISTS (
					SELECT 1 FROM record_comments reply WHERE (reply.tenant_id,reply.project_id,reply.record_id,reply.parent_comment_id)=
						($1,$2,$3,record_comments.id) AND reply.deleted_at IS NULL)))
				AND ($4::timestamptz IS NULL OR (created_at,id)<($4,NULLIF($5,'')::uuid))
				ORDER BY created_at DESC,record_comments.id DESC LIMIT $6`,
				actor.TenantID(), projectID, recordID, position.At, position.ID, limit+1, input.TopLevel)
		}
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
		if err := access.loadCommentDetails(ctx, recordID, page.Items); err != nil {
			return err
		}
		if input.TopLevel {
			if err := access.loadLatestCommentReplies(ctx, recordID, page.Items); err != nil {
				return err
			}
		}
		return access.loadCommentActions(ctx, recordID, page.Items)
	})
	if err != nil {
		return workitembiz.RecordCommentPage{}, err
	}
	return page, nil
}

// RecordComment returns one non-deleted comment on recordID.
func (s *Service) RecordComment(ctx context.Context, actor workitembiz.Actor, projectID, recordID, commentID string) (workitembiz.RecordComment, error) {
	if !workitembiz.ValidRecordCommentID(commentID) {
		return workitembiz.RecordComment{}, invalid("invalid_identifier", "请选择有效的评论标识")
	}
	var result workitembiz.RecordComment
	err := s.readRecordComments(ctx, actor, projectID, recordID, func(access recordAccess) error {
		var err error
		result, err = access.findRecordComment(ctx, recordID, commentID)
		if err != nil {
			return err
		}
		items := []workitembiz.RecordComment{result}
		err = access.loadCommentActions(ctx, recordID, items)
		result = items[0]
		return err
	})
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	return result, nil
}

func (s *Service) readRecordComments(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, read func(recordAccess) error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !workitembiz.ConfigIdentifier.MatchString(projectID) || !workitembiz.ConfigIdentifier.MatchString(recordID) {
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

func (access recordAccess) findRecordComment(ctx context.Context, recordID, commentID string) (workitembiz.RecordComment, error) {
	item, err := scanRecordComment(access.tx.QueryRowContext(ctx, `SELECT `+recordCommentReadColumns+` FROM record_comments
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4::uuid) AND deleted_at IS NULL`,
		access.actor.TenantID(), access.projectID, recordID, commentID))
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordComment{}, missing("record_comment_not_found", "评论不存在或无法访问")
	}
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	items := []workitembiz.RecordComment{item}
	err = access.loadCommentDetails(ctx, recordID, items)
	return items[0], err
}

func (access recordAccess) loadCommentDetails(ctx context.Context, recordID string, items []workitembiz.RecordComment) error {
	if len(items) == 0 {
		return nil
	}
	roots := make([]string, 0, len(items))
	live := make([]string, 0, len(items))
	for i := range items {
		if items[i].ParentCommentID == "" {
			roots = append(roots, items[i].ID)
		}
		if !items[i].Deleted {
			live = append(live, items[i].ID)
		}
	}
	if len(roots) > 0 {
		if err := access.loadCommentReplyCounts(ctx, recordID, roots, items); err != nil {
			return err
		}
	}
	if len(live) == 0 {
		return nil
	}
	if err := access.loadCommentFiles(ctx, recordID, items); err != nil {
		return err
	}
	reactions, err := access.commentReactions(ctx, recordID, live)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].Reactions = sliceOrEmpty(reactions[items[i].ID])
	}
	return nil
}

func (access recordAccess) loadCommentActions(ctx context.Context, recordID string, items []workitembiz.RecordComment) error {
	if len(items) == 0 {
		return nil
	}
	archived, err := access.recordArchived(ctx, recordID)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].Actions = items[i].AllowedActions(access.memberID(), access.admin, archived)
		for j, reply := range items[i].LatestReplies {
			items[i].LatestReplies[j].Actions = reply.AllowedActions(access.memberID(), access.admin, archived)
		}
	}
	return nil
}

func (access recordAccess) recordArchived(ctx context.Context, recordID string) (bool, error) {
	var archived bool
	err := access.tx.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, recordID).Scan(&archived)
	return archived, err
}

func (access recordAccess) loadLatestCommentReplies(ctx context.Context, recordID string, roots []workitembiz.RecordComment) error {
	positions := make(map[string]int, len(roots))
	ids := make([]string, 0, len(roots))
	for i, root := range roots {
		if root.ReplyCount != nil && *root.ReplyCount > 0 {
			positions[root.ID] = i
			ids = append(ids, root.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT `+recordCommentReadColumns+` FROM unnest($4::uuid[]) AS thread(root_id)
		CROSS JOIN LATERAL (SELECT * FROM record_comments reply
			WHERE (reply.tenant_id,reply.project_id,reply.record_id,reply.parent_comment_id)=($1,$2,$3,thread.root_id) AND reply.deleted_at IS NULL
			ORDER BY reply.created_at DESC,reply.id DESC LIMIT $5) record_comments
		ORDER BY record_comments.created_at,record_comments.id`,
		access.actor.TenantID(), access.projectID, recordID, ids, workitemmodel.RecordCommentLatestReplies)
	replies, err := scanRows(rows, err, scanRecordComment)
	if err != nil {
		return err
	}
	if err := access.loadCommentDetails(ctx, recordID, replies); err != nil {
		return err
	}
	for _, reply := range replies {
		root := &roots[positions[reply.ParentCommentID]]
		root.LatestReplies = append(root.LatestReplies, reply)
	}
	return nil
}

func (access recordAccess) loadCommentReplyCounts(ctx context.Context, recordID string, ids []string, items []workitembiz.RecordComment) error {
	rows, err := access.tx.QueryContext(ctx, `SELECT parent_comment_id::text,count(*) FROM record_comments
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND parent_comment_id=ANY($4::uuid[])
		AND deleted_at IS NULL GROUP BY parent_comment_id`, access.actor.TenantID(), access.projectID, recordID, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	counts := make(map[string]int, len(ids))
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		counts[id] = count
	}
	for i := range items {
		if items[i].ReplyCount != nil {
			*items[i].ReplyCount = counts[items[i].ID]
		}
	}
	return rows.Err()
}

// CreateRecordComment creates a work-item comment with transactional
// idempotency replay, @-mention validation, search indexing, and event emission.
func (s *Service) CreateRecordComment(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.CreateRecordCommentInput, idempotencyKey string,
) (workitembiz.RecordComment, error) {
	body, mentions, err := workitemmodel.NormalizeCommentContent(actor.MemberID(), input.Body, input.MentionMemberIDs, input.FileIDs)
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	if input.ParentCommentID != "" {
		if err := workitemmodel.ValidateCommentParent(input.ParentCommentID, false); err != nil {
			return workitembiz.RecordComment{}, err
		}
	}
	if idempotencyKey != "" {
		if err := workitemmodel.ValidateIdempotencyKey(idempotencyKey); err != nil {
			return workitembiz.RecordComment{}, err
		}
	}
	input.Body, input.MentionMemberIDs = body, mentions
	receiptScope := workitemmodel.NewIdempotencyReceiptScope(actor, projectID, createRecordCommentOperation, idempotencyKey)
	receiptScope.RecordID = recordID
	var result workitembiz.RecordComment
	err = s.writeRecordComment(ctx, actor, projectID, recordID, func(access recordAccess) error {
		result, _, err = s.insertRecordComment(ctx, access, recordID, input, receiptScope)
		return err
	})
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	return result, nil
}

// insertRecordComment writes the comment once for each idempotency key. The
// second result is false when an earlier request already wrote it.
func (s *Service) insertRecordComment(ctx context.Context, access recordAccess, recordID string, input workitembiz.CreateRecordCommentInput,
	receiptScope workitemmodel.IdempotencyReceiptScope,
) (workitembiz.RecordComment, bool, error) {
	none := workitembiz.RecordComment{}
	digest := input.RequestDigest(recordID)
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if receiptScope.Key != "" {
		receipt, err := lookupIdempotencyReceipt(ctx, tx, receiptScope)
		if err != nil {
			return none, false, err
		}
		if receipt != nil {
			if err := receipt.RequireHash(digest, idempotencyConflictMessage); err != nil {
				return none, false, err
			}
			var previous recordCommentCreateReceipt
			if err := json.Unmarshal(receipt.Response, &previous); err != nil {
				return none, false, err
			}
			comment, err := access.findRecordComment(ctx, recordID, previous.CommentID)
			return comment, false, err
		}
	}
	if input.ParentCommentID != "" {
		// The item lock serializes this check with deletion and moves.
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_comments
			WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4::uuid)
			AND deleted_at IS NULL AND parent_comment_id IS NULL)`,
			actor.TenantID(), projectID, recordID, input.ParentCommentID).Scan(&valid); err != nil {
			return none, false, err
		}
		if !valid {
			return none, false, workitemmodel.InvalidCommentParent()
		}
	}
	unreadable, err := access.checkRecordCommentMentionTargets(ctx, recordID, input.MentionMemberIDs)
	if err != nil {
		return none, false, err
	}
	id, err := newSystemID()
	if err != nil {
		return none, false, err
	}
	result, err := scanRecordComment(tx.QueryRowContext(ctx, `INSERT INTO record_comments
		(tenant_id,project_id,record_id,author_member_id,body,parent_comment_id,id)
		VALUES ($1,$2,$3::uuid,$4,$5,NULLIF($6,'')::uuid,$7::uuid)
		RETURNING `+recordCommentWriteColumns, actor.TenantID(), projectID, recordID, actor.MemberID(), input.Body, input.ParentCommentID, id))
	if err != nil {
		return none, false, err
	}
	if len(input.FileIDs) > 0 {
		if err := access.replaceCommentFiles(ctx, result, workitemmodel.PlanCommentFiles(nil, input.FileIDs)); err != nil {
			return none, false, err
		}
		if err := access.refreshCommentFiles(ctx, &result); err != nil {
			return none, false, err
		}
	}
	if err := s.syncRecordCommentSearchDocument(ctx, tx, actor.TenantID(), projectID, result); err != nil {
		return none, false, err
	}
	result.MentionMemberIDs = sliceOrEmpty(input.MentionMemberIDs)
	mentionEvent, err := access.saveRecordCommentMentions(ctx, result, result.MentionMemberIDs, nil)
	if err != nil {
		return none, false, err
	}
	mentionEvent.UnreadableMemberIDs = unreadable
	if err := s.appendRecordCommentEvent(ctx, access, recordCommentCreatedEvent, result, nil); err != nil {
		return none, false, err
	}
	if err := s.appendRecordCommentMentionEvent(ctx, access, recordID, mentionEvent); err != nil {
		return none, false, err
	}
	if receiptScope.Key != "" {
		if err := saveIdempotencyReceipt(ctx, tx, receiptScope, digest, recordCommentCreateReceipt{CommentID: result.ID}); err != nil {
			return none, false, err
		}
	}
	return result, true, nil
}

func (access recordAccess) refreshCommentFiles(ctx context.Context, item *workitembiz.RecordComment) error {
	items := []workitembiz.RecordComment{*item}
	if err := access.loadCommentFiles(ctx, item.RecordID, items); err != nil {
		return err
	}
	item.Files = items[0].Files
	return nil
}

func (s *Service) UpdateRecordComment(ctx context.Context, actor workitembiz.Actor, projectID, recordID, commentID string,
	input workitembiz.UpdateRecordCommentInput,
) (workitembiz.RecordComment, error) {
	body, mentions, err := workitemmodel.NormalizeCommentContent(actor.MemberID(), input.Body, input.MentionMemberIDs, input.FileIDs)
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	input.Body, input.MentionMemberIDs = body, mentions
	var result workitembiz.RecordComment
	err = s.changeRecordComment(ctx, actor, projectID, recordID, commentID, input.Revision, false,
		func(access recordAccess, current workitembiz.RecordComment) error {
			result = current
			edit := current.PlanEdit(input)
			var unreadable []string
			var err error
			// An explicit replacement must still be eligible even when unchanged.
			if mentions != nil {
				unreadable, err = access.checkRecordCommentMentionTargets(ctx, recordID, mentions)
				if err != nil {
					return err
				}
			}
			if !edit.Changed() {
				return nil
			}
			if err := access.replaceCommentFiles(ctx, current, edit.Files); err != nil {
				return err
			}
			result, err = scanRecordComment(access.tx.QueryRowContext(ctx, `UPDATE record_comments
				SET body=$6,revision=revision+1,updated_at=GREATEST(updated_at,statement_timestamp())
				WHERE (tenant_id,project_id,record_id,id,revision)=($1,$2,$3,$4::uuid,$5) AND deleted_at IS NULL
				RETURNING `+recordCommentWriteColumns, actor.TenantID(), projectID, recordID, commentID, input.Revision, body))
			if errors.Is(err, sql.ErrNoRows) {
				return workitemmodel.StaleRecordCommentRevision()
			}
			if err != nil {
				return err
			}
			result.MentionMemberIDs = edit.Mentions
			result.ReplyCount, result.Reactions, result.Files = current.ReplyCount, current.Reactions, current.Files
			if edit.Files.IDs != nil {
				if err := access.refreshCommentFiles(ctx, &result); err != nil {
					return err
				}
			}
			if edit.BodyChanged || edit.Files.IDs != nil {
				if err := s.syncRecordCommentSearchDocument(ctx, access.tx, actor.TenantID(), projectID, result); err != nil {
					return err
				}
			}
			mentionEvent, err := access.saveRecordCommentMentions(ctx, result, edit.AddedMentions, edit.RemovedMentions)
			if err != nil {
				return err
			}
			mentionEvent.UnreadableMemberIDs = unreadable
			if err := s.appendRecordCommentEvent(ctx, access, recordCommentUpdatedEvent, result, edit.RemovedMentions); err != nil {
				return err
			}
			return s.appendRecordCommentMentionEvent(ctx, access, recordID, mentionEvent)
		})
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	return result, nil
}

// DeleteRecordComment soft-deletes a comment, removes its search index fragment, and records the audit event.
func (s *Service) DeleteRecordComment(ctx context.Context, actor workitembiz.Actor, projectID, recordID, commentID string, revision int64) error {
	return s.changeRecordComment(ctx, actor, projectID, recordID, commentID, revision, true,
		func(access recordAccess, current workitembiz.RecordComment) error {
			err := access.tx.QueryRowContext(ctx, `UPDATE record_comments
				SET deleted_at=GREATEST(updated_at,statement_timestamp()),deleted_by_member_id=$6,revision=revision+1,
					updated_at=GREATEST(updated_at,statement_timestamp())
				WHERE (tenant_id,project_id,record_id,id,revision)=($1,$2,$3,$4::uuid,$5) AND deleted_at IS NULL RETURNING revision`,
				actor.TenantID(), projectID, recordID, commentID, revision, actor.MemberID()).Scan(&current.Revision)
			if errors.Is(err, sql.ErrNoRows) {
				return workitemmodel.StaleRecordCommentRevision()
			}
			if err != nil {
				return err
			}
			if err := access.replaceCommentFiles(ctx, current, workitemmodel.PlanCommentFiles(current.Files, []string{})); err != nil {
				return err
			}
			if _, err := access.tx.ExecContext(ctx, `DELETE FROM record_comment_reactions
				WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4::uuid)`,
				actor.TenantID(), projectID, recordID, commentID); err != nil {
				return err
			}
			if err := s.removeRecordCommentSearchDocument(ctx, access.tx, actor.TenantID(), projectID, recordID, commentID); err != nil {
				return err
			}
			return s.appendRecordCommentEvent(ctx, access, recordCommentDeletedEvent, current, current.MentionMemberIDs)
		})
}

func (s *Service) changeRecordComment(ctx context.Context, actor workitembiz.Actor, projectID, recordID, commentID string, revision int64,
	deleting bool, change func(recordAccess, workitembiz.RecordComment) error,
) error {
	if !workitembiz.ValidRecordCommentID(commentID) {
		return invalid("invalid_identifier", "请选择有效的评论标识")
	}
	if err := workitemmodel.ValidatePositiveRevision(revision); err != nil {
		return err
	}
	return s.writeRecordComment(ctx, actor, projectID, recordID, func(access recordAccess) error {
		current, err := access.findRecordComment(ctx, recordID, commentID)
		if err != nil {
			return err
		}
		if err := current.RequireChange(actor.MemberID(), access.admin, deleting, revision); err != nil {
			return err
		}
		return change(access, current)
	})
}

func (s *Service) writeRecordComment(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, write func(recordAccess) error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !workitembiz.ConfigIdentifier.MatchString(projectID) || !workitembiz.ConfigIdentifier.MatchString(recordID) {
		return invalid("invalid_identifier", "请选择有效的项目与工作项标识")
	}
	return s.writeOrdinaryProjectRecord(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordCommentWriteAccess(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		return write(access)
	})
}

func loadRecordCommentWriteAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, recordID string) (recordAccess, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "comment.write")
	if err != nil {
		return recordAccess{}, err
	}
	access, err := loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
	if err != nil {
		return recordAccess{}, err
	}
	if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
		return recordAccess{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return recordAccess{}, err
	}
	archived, err := access.recordArchived(ctx, recordID)
	if err != nil {
		return recordAccess{}, err
	}
	if err := workitemmodel.RequireCommentWritable(archived); err != nil {
		return recordAccess{}, err
	}
	return access, nil
}

func (access recordAccess) checkRecordCommentMentionTargets(ctx context.Context, recordID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	// The author can read this item, but other project members may have
	// different roles or audience grants. Lock the relevant policy groups once.
	var groups []byte
	if err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`)
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID(), access.projectID, recordID).Scan(&groups); err != nil {
		return nil, err
	}
	var groupIDs []string
	if err := json.Unmarshal(groups, &groupIDs); err != nil {
		return nil, err
	}
	if err := access.lockRecordVisibilityGroups(ctx, groupIDs); err != nil {
		return nil, err
	}
	// A human's attempt to consult a configured project agent must survive
	// denial. The mention is not a read grant and cannot deliver a notification.
	direct := access.actor.Kind() == authz.Member && automationtx.CauseFrom(ctx, access.tx, access.actor.TenantID()) == (automationmodel.Cause{})
	var allowed int
	var excluded []byte
	err := access.tx.QueryRowContext(ctx, `WITH targets AS MATERIALIZED (
		SELECT member.id, member.kind, CASE WHEN (`+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("member.id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`)
			THEN TRUE ELSE FALSE END AS readable
		FROM records item
		JOIN project_members membership ON (membership.tenant_id,membership.project_id)=(item.tenant_id,item.project_id)
		JOIN tenant_members member ON (member.tenant_id,member.id)=(membership.tenant_id,membership.member_id)
		LEFT JOIN users account ON account.id=member.user_id
		WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3) AND membership.member_id=ANY($4::text[])
			AND member.status='active' AND (member.user_id IS NULL OR account.status='active')
	) SELECT count(*),jsonb_agg(id) FILTER (WHERE NOT readable) FROM targets
	WHERE readable OR ($5 AND kind='agent'
		AND EXISTS (SELECT 1 FROM agents WHERE tenant_id=$1 AND agent_id=targets.id)
		AND EXISTS (SELECT 1 FROM tenant_members author JOIN users u ON u.id=author.user_id
			WHERE author.tenant_id=$1 AND author.id=$6 AND author.kind='human' AND author.status='active' AND u.status='active'))`,
		access.actor.TenantID(), access.projectID, recordID, ids, direct, access.actor.MemberID()).Scan(&allowed, &excluded)
	if err != nil {
		return nil, err
	}
	if allowed != len(ids) {
		return nil, invalid("invalid_record_comment_mentions", "被提及的人须为能够读取此工作项的有效项目成员")
	}
	var unreadable []string
	if len(excluded) > 0 {
		if err := json.Unmarshal(excluded, &unreadable); err != nil {
			return nil, err
		}
	}
	return unreadable, nil
}

func (access recordAccess) saveRecordCommentMentions(ctx context.Context, item workitembiz.RecordComment, added, removed []string) (RecordCommentMentionEventData, error) {
	var event RecordCommentMentionEventData
	desired := item.MentionMemberIDs
	if len(added) == 0 && len(removed) == 0 {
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

func (s *Service) appendRecordCommentEvent(ctx context.Context, access recordAccess, kind string, item workitembiz.RecordComment, removed []string) error {
	resource := ProjectEventResource{Type: "record_comment", ID: item.ID, Revision: item.Revision}
	return s.appendProjectEvent(ctx, access.tx, access.actor, access.projectID, kind, resource,
		workitemmodel.RecordCommentEventData{RecordID: item.RecordID, CommentID: item.ID, RemovedMemberIDs: removed})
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
	return s.appendProjectEvent(ctx, access.tx, access.actor, access.projectID, eventmodel.RecordCommentMentionedEvent, resource, data)
}
