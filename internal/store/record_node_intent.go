package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/workitemkit"
)

const (
	singleNodeIntent   = "node_action"
	batchNodeIntent    = "batch_node_action"
	maxNodeIntentBytes = 1 << 18
)

type nodeIntentPlan struct {
	operation        string
	idempotencyKey   string
	expectedRevision int64
	items            []RecordBatchNodeActionItem
	notification     *notificationNodeIntentProof
}

func (s *Store) enqueueRecordNodeIntentCommand(ctx context.Context, actor Principal, projectID, recordID, nodeID,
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

func staleRecordBatchConfig() error {
	return conflict("stale_config_revision", "项目配置已更新，请刷新后重新预检")
}

func (s *Store) enqueueRecordNodeIntent(ctx context.Context, actor Principal, projectID string,
	plan nodeIntentPlan,
) (RecordNodeIntentReceipt, error) {
	ctx = s.withNotificationWriter(ctx)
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
	intentWriter, err := recordNodeIntentWriterFrom(ctx)
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	receipt.ID = id
	receipt.AcceptedAt, receipt.ExpiresAt, err = intentWriter.InsertNodeIntentTx(ctx, tx, workitemkit.NodeIntentRow{
		TenantID: actor.TenantID, ProjectID: projectID, ID: id, ActorMemberID: actor.MemberID,
		Operation: plan.operation, IdempotencyKey: plan.idempotencyKey, RequestDigest: digest[:],
		ProjectConfigRevision: revision, MemberFence: memberFence[:], ItemCount: len(items), ExpiresAt: expires,
	})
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
	intentWriter, err := recordNodeIntentWriterFrom(ctx)
	if err != nil {
		return err
	}
	return intentWriter.SupersedeSingleNodeConsentTx(ctx, access.tx, workitemkit.NodeConsentSupersession{
		TenantID: access.actor.TenantID, ProjectID: access.projectID, RecordID: item.ID,
		NodeID: item.NodeID, Attempt: item.Attempt, ActorMemberID: access.actor.MemberID, IntentID: id,
	})
}

func execNodeIntentItems(ctx context.Context, tx *sql.Tx, tenantID, projectID, id string, payload []byte) error {
	intentWriter, err := recordNodeIntentWriterFrom(ctx)
	if err != nil {
		return err
	}
	return intentWriter.InsertNodeIntentItemsTx(ctx, tx, tenantID, projectID, id, payload)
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

// authorizeNodeIntentWithdrawal checks, inside the workitem domain's
// withdrawal transaction, that actor may withdraw its own pending intents.
func authorizeNodeIntentWithdrawal(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) error {
	if _, err := recordAuthorizationContext(tx, actor, projectID, "node_attempt.withdraw_intent"); err != nil {
		return err
	}
	access, _, err := authorizeNodeIntentWrite(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	_, err = access.nodeIntentMemberFence(ctx)
	return err
}
