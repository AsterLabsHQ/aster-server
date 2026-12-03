package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

const (
	singleNodeIntent   = "node_action"
	batchNodeIntent    = "batch_node_action"
	maxNodeIntentBytes = 1 << 18
)

type RecordNodeIntentReceipt struct {
	ID         string    `json:"id"`
	AcceptedAt time.Time `json:"acceptedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

type nodeIntentPlan struct {
	operation        string
	idempotencyKey   string
	expectedRevision int64
	items            []RecordBatchNodeActionItem
	notification     *notificationNodeIntentProof
}

func (s *Store) EnqueueRecordNodeIntent(ctx context.Context, actor Principal, projectID, recordID, nodeID,
	key string, input RecordNodeActionInput,
) (RecordNodeIntentReceipt, error) {
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(nodeID) {
		return RecordNodeIntentReceipt{}, invalid("invalid_identifier", "工作项或节点标识无效")
	}
	input = normalizeRecordNodeAction(input)
	if err := validateRecordNodeAction(input); err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: singleNodeIntent, idempotencyKey: key,
		items: []RecordBatchNodeActionItem{{ID: recordID, NodeID: nodeID, RecordNodeActionInput: input}},
	})
}

func (s *Store) EnqueueRecordNodeIntentBatch(ctx context.Context, actor Principal, projectID string,
	input RecordBatchNodeActionInput,
) (RecordNodeIntentReceipt, error) {
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	if input.PreviewHash != hex.EncodeToString(plan.digest[:]) {
		return RecordNodeIntentReceipt{}, conflict("invalid_record_batch_preview", "批量节点操作内容或修订号已变化，请重新预检")
	}
	return s.enqueueRecordNodeIntent(ctx, actor, projectID, nodeIntentPlan{
		operation: batchNodeIntent, idempotencyKey: input.IdempotencyKey, expectedRevision: input.ExpectedConfigRevision, items: plan.items,
	})
}

func (s *Store) PreviewRecordNodeIntentBatch(ctx context.Context, actor Principal, projectID string,
	input RecordBatchNodeActionInput,
) (RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	defer tx.Rollback()
	_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return RecordBatchUpdatePreview{}, staleRecordBatchConfig()
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.projectEditor = role == "admin", role == "editor"
	if _, err := access.readNodeIntentMemberFence(ctx, false); err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	result := RecordBatchUpdatePreview{ConfigRevision: revision, CanApply: true,
		Items: make([]RecordBatchUpdatePreviewItem, 0, len(plan.items))}
	claims := make(map[string]string)
	for _, row := range plan.items {
		item := RecordBatchUpdatePreviewItem{ID: row.ID, Allowed: true}
		admitted, err := access.admitRecordNodeAction(ctx, row.ID, row.NodeID, row.RecordNodeActionInput, true)
		if err == nil {
			_, err = access.nodeIntentAttachments(ctx, admitted, claims)
		}
		if err != nil {
			var problem *Error
			if !errors.As(err, &problem) || problem.Status >= 500 {
				return RecordBatchUpdatePreview{}, err
			}
			result.CanApply = false
			item.Allowed, item.Code, item.Message = false, problem.Code, problem.Message
		}
		result.Items = append(result.Items, item)
	}
	if result.CanApply {
		result.PreviewHash = hex.EncodeToString(plan.digest[:])
	}
	return result, tx.Commit()
}

func (s *Store) enqueueRecordNodeIntent(ctx context.Context, actor Principal, projectID string,
	plan nodeIntentPlan,
) (RecordNodeIntentReceipt, error) {
	if !configIdentifier.MatchString(plan.idempotencyKey) {
		return RecordNodeIntentReceipt{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	var notificationID string
	if plan.notification != nil {
		notificationID = plan.notification.claims.NotificationID
	}
	raw, err := json.Marshal(struct {
		Operation        string
		NotificationID   string
		ExpectedRevision int64
		Items            []RecordBatchNodeActionItem
	}{plan.operation, notificationID, plan.expectedRevision, plan.items})
	if err != nil || len(raw) > maxNodeIntentBytes {
		return RecordNodeIntentReceipt{}, invalid("invalid_fields", "节点提交内容无效或超过大小限制")
	}
	digest := sha256.Sum256(raw)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	defer tx.Rollback()
	access, revision, err := authorizeNodeIntentWrite(ctx, tx, actor, projectID)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	memberFence, err := access.nodeIntentMemberFence(ctx)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	if plan.notification != nil {
		if err := access.verifyNotificationNodeIntent(ctx, *plan.notification); err != nil {
			return RecordNodeIntentReceipt{}, err
		}
	}
	receipt, found, err := access.replayNodeIntent(ctx, plan, digest)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	if found {
		return receipt, tx.Commit()
	}
	if plan.notification != nil {
		if err := access.requireCurrentNotificationNodeIntent(ctx, *plan.notification); err != nil {
			return RecordNodeIntentReceipt{}, err
		}
	}
	if plan.operation == batchNodeIntent && revision != plan.expectedRevision {
		return RecordNodeIntentReceipt{}, staleRecordBatchConfig()
	}

	var expires sql.NullTime
	claims := make(map[string]string)
	type storedItem struct {
		RecordID string          `json:"record_id"`
		NodeID   string          `json:"node_id"`
		Attempt  int             `json:"attempt"`
		Fence    string          `json:"fence"`
		Input    json.RawMessage `json:"input"`
	}
	items := make([]storedItem, 0, len(plan.items))
	for _, item := range plan.items {
		admitted, err := access.admitRecordNodeAction(ctx, item.ID, item.NodeID, item.RecordNodeActionInput, plan.operation == batchNodeIntent)
		if err != nil {
			return RecordNodeIntentReceipt{}, err
		}
		fence, err := access.nodeIntentItemFence(ctx, admitted)
		if err != nil {
			return RecordNodeIntentReceipt{}, err
		}
		attachmentExpiry, err := access.nodeIntentAttachments(ctx, admitted, claims)
		if err != nil {
			return RecordNodeIntentReceipt{}, err
		}
		if attachmentExpiry.Valid && (!expires.Valid || attachmentExpiry.Time.Before(expires.Time)) {
			expires = attachmentExpiry
		}
		payload, err := encodeNodeIntentItem(admitted.input)
		if err != nil {
			return RecordNodeIntentReceipt{}, err
		}
		items = append(items, storedItem{item.ID, item.NodeID, item.Attempt, hex.EncodeToString(fence[:]), payload})
	}
	id, err := newSystemID()
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	receipt.ID = id
	err = tx.QueryRowContext(ctx, `WITH admission AS (SELECT clock_timestamp() accepted_at)
        INSERT INTO record_node_intents (tenant_id,project_id,id,actor_member_id,operation,idempotency_key,request_digest,
            project_config_revision,member_fence,item_count,accepted_at,expires_at,next_attempt_at)
        SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,accepted_at,
            LEAST(accepted_at + interval '30 minutes', $11::timestamptz),accepted_at
        FROM admission WHERE $11::timestamptz IS NULL OR $11 > accepted_at
        RETURNING accepted_at,expires_at`, actor.TenantID, projectID, id, actor.MemberID, plan.operation, plan.idempotencyKey,
		digest[:], revision, memberFence[:], len(items), expires).Scan(&receipt.AcceptedAt, &receipt.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordNodeIntentReceipt{}, invalidAttachmentReference()
	}
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	err = execNodeIntentItems(ctx, tx, actor.TenantID, projectID, id, payload)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	if isSingleNodeIntent(plan.operation) && plan.items[0].Action == "confirm" {
		if err := access.supersedeSingleNodeConsent(ctx, id, plan.items[0]); err != nil {
			return RecordNodeIntentReceipt{}, err
		}
	}
	return receipt, tx.Commit()
}

func (access recordAccess) supersedeSingleNodeConsent(ctx context.Context, id string, item RecordBatchNodeActionItem) error {
	// A newly accepted opinion supersedes this member's earlier single
	// opinion as part of the same admission. Replays cannot reverse it.
	_, err := access.tx.ExecContext(ctx, `WITH superseded AS (
        UPDATE record_node_intents intent SET state='revoked',next_attempt_at=NULL,
            finished_at=clock_timestamp(),diagnostic_code='superseded'
        FROM record_node_intent_items prior
        WHERE (prior.tenant_id,prior.project_id,prior.intent_id)=(intent.tenant_id,intent.project_id,intent.id)
            AND (prior.tenant_id,prior.project_id,prior.record_id,prior.node_id,prior.attempt)=($1,$2,$3,$4,$5)
            AND intent.actor_member_id=$6 AND intent.id<>$7 AND intent.operation IN ('node_action','notification_node_action')
            AND intent.state='pending' AND prior.input->>'action'='confirm'
        RETURNING intent.id
    )
    DELETE FROM record_node_intent_items
    WHERE (tenant_id,project_id)=($1,$2) AND intent_id IN (SELECT id FROM superseded)`,
		access.actor.TenantID, access.projectID, item.ID, item.NodeID, item.Attempt, access.actor.MemberID, id)
	return err
}

func execNodeIntentItems(ctx context.Context, tx *sql.Tx, tenantID, projectID, id string, payload []byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO record_node_intent_items
            (tenant_id,project_id,intent_id,record_id,node_id,attempt,authorization_fence,input)
        SELECT $1,$2,$3,item.record_id,item.node_id,item.attempt,decode(item.fence,'hex'),item.input
        FROM jsonb_to_recordset($4::jsonb) AS item(record_id uuid,node_id text,attempt integer,fence text,input jsonb)`,
		tenantID, projectID, id, string(payload))
	return err
}

func (access recordAccess) replayNodeIntent(ctx context.Context, plan nodeIntentPlan,
	digest [sha256.Size]byte,
) (RecordNodeIntentReceipt, bool, error) {
	var receipt RecordNodeIntentReceipt
	var prior []byte
	err := access.tx.QueryRowContext(ctx, `SELECT id::text,accepted_at,expires_at,request_digest
        FROM record_node_intents
        WHERE (tenant_id,project_id,actor_member_id,operation,idempotency_key)=($1,$2,$3,$4,$5)`,
		access.actor.TenantID, access.projectID, access.actor.MemberID, plan.operation, plan.idempotencyKey).
		Scan(&receipt.ID, &receipt.AcceptedAt, &receipt.ExpiresAt, &prior)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordNodeIntentReceipt{}, false, nil
	}
	if err != nil {
		return RecordNodeIntentReceipt{}, false, err
	}
	if !bytes.Equal(prior, digest[:]) {
		return RecordNodeIntentReceipt{}, false, conflict("idempotency_key_conflict", "此幂等键已用于其他节点提交")
	}
	for _, item := range plan.items {
		if err := access.requireVisible(ctx, item.ID); err != nil {
			return RecordNodeIntentReceipt{}, false, err
		}
	}
	return receipt, true, nil
}

func authorizeNodeIntentWrite(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (recordAccess, int64, error) {
	if _, err := recordAuthorizationSubject(actor); err != nil {
		return recordAccess{}, 0, err
	}
	if actor.IsApplication() {
		return recordAccess{}, 0, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return recordAccess{}, 0, err
	}
	return loadNodeActionMemberAccess(ctx, tx, actor, projectID)
}

func (s *Store) WithdrawRecordNodeIntent(ctx context.Context, actor Principal, projectID, id string) (RecordNodeIntentReceipt, error) {
	if !ValidWorkItemID(id) {
		return RecordNodeIntentReceipt{}, invalid("invalid_identifier", "节点提交标识无效")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	defer tx.Rollback()
	if _, err := recordAuthorizationContext(tx, actor, projectID, "node_attempt.withdraw_intent"); err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	access, _, err := authorizeNodeIntentWrite(ctx, tx, actor, projectID)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	if _, err := access.nodeIntentMemberFence(ctx); err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	var receipt RecordNodeIntentReceipt
	err = tx.QueryRowContext(ctx, `SELECT id::text,accepted_at,expires_at FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4) FOR UPDATE`, actor.TenantID, projectID, id, actor.MemberID).
		Scan(&receipt.ID, &receipt.AcceptedAt, &receipt.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordNodeIntentReceipt{}, missing("node_intent_not_found", "节点提交不存在或无法访问")
	}
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE record_node_intents
        SET state='revoked',next_attempt_at=NULL,finished_at=clock_timestamp(),diagnostic_code='withdrawn'
        WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`, actor.TenantID, projectID, id)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	if affected != 0 {
		if err := clearNodeIntentPayload(ctx, tx, nodeIntentCoordinate{tenantID: actor.TenantID, projectID: projectID, id: id}); err != nil {
			return RecordNodeIntentReceipt{}, err
		}
	}
	return receipt, tx.Commit()
}

func clearNodeIntentPayload(ctx context.Context, tx *sql.Tx, coordinate nodeIntentCoordinate) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_node_intent_items
        WHERE (tenant_id,project_id,intent_id)=($1,$2,$3)`, coordinate.tenantID, coordinate.projectID, coordinate.id)
	return err
}
