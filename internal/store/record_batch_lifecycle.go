package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const recordBatchLifecycleOperation = "batch_record_lifecycle"

type RecordBatchLifecycleInput struct {
	Action                 string              `json:"action"`
	ExpectedConfigRevision int64               `json:"expectedConfigRevision"`
	Items                  []WorkItemBatchItem `json:"items"`
	PreviewHash            string              `json:"previewHash,omitempty"`
	IdempotencyKey         string              `json:"-"`
}

type RecordBatchLifecyclePreviewItem struct {
	ID         string `json:"id"`
	Allowed    bool   `json:"allowed"`
	WillChange bool   `json:"willChange,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

type RecordBatchLifecyclePreview struct {
	Action         string                            `json:"action"`
	ConfigRevision int64                             `json:"configRevision"`
	CanApply       bool                              `json:"canApply"`
	Items          []RecordBatchLifecyclePreviewItem `json:"items"`
	ExecutionOrder []string                          `json:"executionOrder,omitempty"`
	PreviewHash    string                            `json:"previewHash,omitempty"`
}

type RecordBatchLifecycleResult struct {
	Action         string              `json:"action"`
	ConfigRevision int64               `json:"configRevision"`
	Items          []WorkItemBatchItem `json:"items"`
}

func normalizeRecordBatchLifecycle(input RecordBatchLifecycleInput) (RecordBatchLifecycleInput, error) {
	if (input.Action != "archive" && input.Action != "restore" && !isRecordRecycleAction(input.Action)) || input.ExpectedConfigRevision < 1 ||
		len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return RecordBatchLifecycleInput{}, invalid("invalid_record_batch_lifecycle", "请选择有效操作，并提供配置修订号及 1 至 50 条工作项")
	}
	input.Items = slices.Clone(input.Items)
	slices.SortFunc(input.Items, func(a, b WorkItemBatchItem) int { return strings.Compare(a.ID, b.ID) })
	for i, item := range input.Items {
		if !item.Revision.Valid() || !configIdentifier.MatchString(item.ID) || (i > 0 && input.Items[i-1].ID == item.ID) {
			return RecordBatchLifecycleInput{}, invalid("invalid_record_batch_lifecycle", "工作项标识须有效且不重复，修订号须有效")
		}
	}
	return input, nil
}

func recordBatchLifecycleHash(actor Principal, projectID string, input RecordBatchLifecycleInput, order []string, confirmedPreview string) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal(struct {
		TenantID, ProjectID, MemberID, Action string
		ConfigRevision                        int64
		Items                                 []WorkItemBatchItem
		ExecutionOrder                        []string
		ConfirmedPreview                      string
	}{actor.TenantID, projectID, actor.MemberID, input.Action, input.ExpectedConfigRevision, input.Items, order, confirmedPreview})
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func invalidRecordBatchLifecyclePreview() error {
	return conflict("invalid_record_batch_lifecycle_preview", "批量操作的工作项、修订号或执行顺序已变化，请重新预检")
}

func (s *Store) PreviewRecordBatchLifecycle(ctx context.Context, actor Principal, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecyclePreview, error) {
	if actor.IsApplication() {
		return RecordBatchLifecyclePreview{}, applicationOperationForbidden()
	}
	input, err := normalizeRecordBatchLifecycle(input)
	if err != nil {
		return RecordBatchLifecyclePreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordBatchLifecyclePreview{}, err
	}
	defer tx.Rollback()
	var access recordAccess
	var revision int64
	if isRecordRecycleAction(input.Action) {
		access, revision, err = loadRecordRecycleAccess(ctx, tx, actor, projectID, false)
	} else {
		revision, _, err = authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err == nil && revision == input.ExpectedConfigRevision {
			access, err = loadRecordAccess(ctx, tx, actor, projectID)
		}
	}
	if err != nil {
		return RecordBatchLifecyclePreview{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return RecordBatchLifecyclePreview{}, staleRecordBatchConfig()
	}
	plan, err := access.planRecordBatchLifecycle(ctx, input)
	if err != nil {
		return RecordBatchLifecyclePreview{}, err
	}
	return plan.preview, tx.Commit()
}

func (s *Store) ApplyRecordBatchLifecycle(ctx context.Context, actor Principal, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecycleResult, error) {
	if actor.IsApplication() {
		return RecordBatchLifecycleResult{}, applicationOperationForbidden()
	}
	input, err := normalizeRecordBatchLifecycle(input)
	if err != nil {
		return RecordBatchLifecycleResult{}, err
	}
	previewBytes, err := hex.DecodeString(input.PreviewHash)
	if err != nil || len(previewBytes) != sha256.Size || input.PreviewHash != hex.EncodeToString(previewBytes) {
		return RecordBatchLifecycleResult{}, invalidRecordBatchLifecyclePreview()
	}
	if input.IdempotencyKey != "" && !configIdentifier.MatchString(input.IdempotencyKey) {
		return RecordBatchLifecycleResult{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	requestDigest, err := recordBatchLifecycleHash(actor, projectID, input, nil, input.PreviewHash)
	if err != nil {
		return RecordBatchLifecycleResult{}, err
	}
	var result RecordBatchLifecycleResult
	err = s.writeRecordBatchLifecycle(ctx, actor, projectID, input.Action, func(access recordAccess, revision int64) error {
		if input.IdempotencyKey != "" {
			replayed, err := access.replayRecordBatchLifecycle(ctx, input.IdempotencyKey, requestDigest, &result)
			if err != nil || replayed {
				return err
			}
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		plan, err := access.planRecordBatchLifecycle(ctx, input)
		if err != nil {
			return err
		}
		if plan.blocked != nil {
			return plan.blocked
		}
		if plan.preview.PreviewHash != input.PreviewHash {
			return invalidRecordBatchLifecyclePreview()
		}
		if err := access.applyRecordBatchLifecycleChanges(ctx, input.Action, plan); err != nil {
			return err
		}
		ids := make([]string, 0, len(input.Items))
		for _, item := range input.Items {
			ids = append(ids, item.ID)
		}
		var revisions []WorkItemBatchItem
		if input.Action == recordDeleteAction {
			// These work items passed the delete action on the original graph.
			// Only their tombstone stamps enter the receipt after deletion.
			revisions, err = access.workItemRecycleBatchRevisions(ctx, ids)
		} else {
			revisions, err = access.lifecycleResultRevisions(ctx, ids)
		}
		if err != nil {
			return err
		}
		result = RecordBatchLifecycleResult{Action: input.Action, ConfigRevision: revision, Items: revisions}
		if input.IdempotencyKey != "" {
			return access.storeRecordBatchLifecycleReceipt(ctx, input.IdempotencyKey, requestDigest, result, plan.preview.ExecutionOrder)
		}
		return nil
	})
	if err != nil {
		return RecordBatchLifecycleResult{}, err
	}
	return result, nil
}

func (s *Store) writeRecordBatchLifecycle(ctx context.Context, actor Principal, projectID, action string,
	write func(recordAccess, int64) error,
) error {
	if isRecordRecycleAction(action) {
		return s.writeRecordRecycleTransaction(ctx, actor, projectID, write)
	}
	return s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		return write(access, revision)
	})
}

func (access recordAccess) applyRecordBatchLifecycleChanges(ctx context.Context, action string, plan recordBatchLifecyclePlan) error {
	for _, id := range plan.preview.ExecutionOrder {
		record := plan.changes[id]
		var err error
		switch action {
		case recordDeleteAction:
			_, err = access.writeRecordDeleted(ctx, record)
		case recordRecoverAction:
			_, err = access.writeRecordRecovered(ctx, record)
		default:
			_, err = access.writeLifecycleChange(ctx, record, action == "archive")
		}
		if err != nil {
			return err
		}
	}
	switch action {
	case "restore":
		_, err := reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, plan.preview.ExecutionOrder...)
		return err
	case "archive", recordDeleteAction:
		return access.reconcileClosedReviewIssues(ctx, plan.preview.ExecutionOrder...)
	default:
		return nil
	}
}

type recordBatchLifecyclePlan struct {
	preview RecordBatchLifecyclePreview
	changes map[string]Record
	blocked error
}

func (plan *recordBatchLifecyclePlan) blockItem(index int, err error) error {
	var domain *Error
	if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
		return err
	}
	item := &plan.preview.Items[index]
	item.Allowed, item.WillChange, item.Code, item.Message = false, false, domain.Code, domain.Message
	if plan.blocked == nil {
		plan.blocked = err
	}
	return nil
}

func (access recordAccess) planRecordBatchLifecycle(ctx context.Context, input RecordBatchLifecycleInput) (recordBatchLifecyclePlan, error) {
	plan := recordBatchLifecyclePlan{
		preview: RecordBatchLifecyclePreview{Action: input.Action, ConfigRevision: input.ExpectedConfigRevision,
			Items: make([]RecordBatchLifecyclePreviewItem, len(input.Items))},
		changes: make(map[string]Record, len(input.Items)),
	}
	archived := input.Action == "archive"
	recycle := isRecordRecycleAction(input.Action)
	for index, item := range input.Items {
		plan.preview.Items[index] = RecordBatchLifecyclePreviewItem{ID: item.ID, Allowed: true}
		record, err := access.loadRecordRecycleTarget(ctx, item.ID, input.Action == recordRecoverAction)
		if err == nil && recycle {
			err = access.requireRecordRecycleAction(ctx, record, input.Action, true)
		}
		if err == nil && !recycle {
			err = access.requireLifecycleAction(ctx, record, archived, true)
		}
		if err == nil {
			err = access.requireLifecycleRevision(ctx, record.ID, input.Action, item.Revision)
		}
		changes := recycle || (record.ArchivedAt != nil) != archived
		if err == nil && changes {
			err = access.requireRecordLifecycleTopology(ctx, record, input.Action)
		}
		if err != nil {
			if err := plan.blockItem(index, err); err != nil {
				return recordBatchLifecyclePlan{}, err
			}
			continue
		}
		if changes {
			plan.changes[record.ID] = record
		}
	}
	var err error
	if recycle {
		err = planRecordBatchOrder(&plan, input.Action == recordDeleteAction, true, func(record Record, earlier []string) error {
			return access.checkRecordRecycleChange(ctx, record, input.Action, earlier, plan.changes)
		})
	} else {
		err = access.planRecordLifecycleOrder(ctx, &plan, archived)
	}
	if err != nil {
		return recordBatchLifecyclePlan{}, err
	}
	if plan.blocked == nil {
		digest, err := recordBatchLifecycleHash(access.actor, access.projectID, input, plan.preview.ExecutionOrder, "")
		if err != nil {
			return recordBatchLifecyclePlan{}, err
		}
		plan.preview.CanApply = true
		plan.preview.PreviewHash = hex.EncodeToString(digest[:])
	} else {
		plan.preview.ExecutionOrder = nil
	}
	return plan, nil
}

func (access recordAccess) replayRecordBatchLifecycle(ctx context.Context, key string, digest [sha256.Size]byte, result *RecordBatchLifecycleResult) (bool, error) {
	var hash, payload []byte
	err := access.tx.QueryRowContext(ctx, `SELECT request_hash, response FROM idempotency_keys
		WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3 AND operation = $4 AND key = $5`,
		access.actor.TenantID, access.projectID, access.actor.MemberID, recordBatchLifecycleOperation, key).Scan(&hash, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var receipt recordBatchLifecycleReceipt
	if err := json.Unmarshal(payload, &receipt); err != nil {
		return false, err
	}
	*result = receipt.RecordBatchLifecycleResult
	for _, row := range result.Items {
		if isRecordRecycleAction(result.Action) {
			if err := access.authorizeRecordRecycleReplay(ctx, row.ID, result.Action); err != nil {
				return false, err
			}
			continue
		}
		record, err := access.loadLifecycleRecord(ctx, row.ID)
		if err != nil {
			return false, err
		}
		if err := access.requireLifecycleAction(ctx, record, result.Action == "archive", true); err != nil {
			return false, err
		}
		if slices.Contains(receipt.ChangedIDs, row.ID) {
			if err := access.requireRecordLifecycleTopology(ctx, record, result.Action); err != nil {
				return false, err
			}
		}
	}
	if !bytes.Equal(hash, digest[:]) {
		return false, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return true, nil
}

type recordBatchLifecycleReceipt struct {
	RecordBatchLifecycleResult
	ChangedIDs []string `json:"changedIds,omitempty"`
}

func (access recordAccess) storeRecordBatchLifecycleReceipt(ctx context.Context, key string, digest [sha256.Size]byte,
	result RecordBatchLifecycleResult, changedIDs []string,
) error {
	payload, err := json.Marshal(recordBatchLifecycleReceipt{RecordBatchLifecycleResult: result, ChangedIDs: changedIDs})
	if err != nil {
		return err
	}
	_, err = access.tx.ExecContext(ctx, `INSERT INTO idempotency_keys (tenant_id, project_id, member_id, operation, key, request_hash, response)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, access.actor.TenantID, access.projectID, access.actor.MemberID,
		recordBatchLifecycleOperation, key, digest[:], string(payload))
	return err
}
