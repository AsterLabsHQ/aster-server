package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const recordBatchNodeActionOperation = "batch_node_actions"

type RecordBatchNodeActionInput struct {
	ExpectedConfigRevision int64                       `json:"expectedConfigRevision"`
	Items                  []RecordBatchNodeActionItem `json:"items"`
	PreviewHash            string                      `json:"previewHash,omitempty"`
	IdempotencyKey         string                      `json:"-"`
}

type RecordBatchNodeActionItem struct {
	ID     string `json:"id"`
	NodeID string `json:"nodeId"`
	RecordNodeActionInput
}

type recordBatchNodeActionPlan struct {
	items  []RecordBatchNodeActionItem
	digest [sha256.Size]byte
}

func prepareRecordBatchNodeActions(actor Principal, projectID string, input RecordBatchNodeActionInput) (recordBatchNodeActionPlan, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return recordBatchNodeActionPlan{}, invalid("invalid_record_batch_node_action", "须提供有效的配置修订号和 1 至 50 条工作项")
	}
	items := slices.Clone(input.Items)
	slices.SortFunc(items, func(a, b RecordBatchNodeActionItem) int { return strings.Compare(a.ID, b.ID) })
	for i := range items {
		item := &items[i]
		if !ValidWorkItemID(item.ID) || !configIdentifier.MatchString(item.NodeID) || (i > 0 && item.ID == items[i-1].ID) {
			return recordBatchNodeActionPlan{}, invalid("invalid_record_batch_node_action", "须提供有效的工作项和节点标识，每个工作项只可提交一次")
		}
		if item.Action != "confirm" && item.Action != "return" {
			return recordBatchNodeActionPlan{}, invalid("invalid_record_batch_node_action", "批量节点操作只支持确认或退回")
		}
		item.Reason = strings.TrimSpace(item.Reason)
		if item.Action == "confirm" && len(item.Values) == 0 {
			item.Values = nil
		}
		if err := validateRecordNodeAction(item.RecordNodeActionInput); err != nil {
			return recordBatchNodeActionPlan{}, err
		}
		if len(item.Values) > 80 {
			return recordBatchNodeActionPlan{}, invalid("invalid_fields", "每条工作项的节点表单最多可提交 80 个字段")
		}
		for id := range item.Values {
			if !configIdentifier.MatchString(id) {
				return recordBatchNodeActionPlan{}, invalid("invalid_fields", "字段标识无效")
			}
		}
	}
	payload, err := json.Marshal(struct {
		Operation, TenantID, ProjectID, MemberID string
		ConfigRevision                           int64
		Items                                    []RecordBatchNodeActionItem
	}{recordBatchNodeActionOperation, actor.TenantID, projectID, actor.MemberID, input.ExpectedConfigRevision, items})
	if err != nil {
		return recordBatchNodeActionPlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchNodeActionPlan{items: items, digest: sha256.Sum256(payload)}, nil
}

func (s *Store) PreviewRecordBatchNodeAction(ctx context.Context, actor Principal, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error) {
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
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return RecordBatchUpdatePreview{}, staleRecordBatchConfig()
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	preview := RecordBatchUpdatePreview{ConfigRevision: revision, CanApply: true,
		Items: make([]RecordBatchUpdatePreviewItem, 0, len(plan.items))}
	attachmentClaims := make(map[string]string)
	for _, row := range plan.items {
		item := RecordBatchUpdatePreviewItem{ID: row.ID, Allowed: true}
		if err := access.previewRecordNodeBatchAction(ctx, revision, row.ID, row.NodeID, row.RecordNodeActionInput, attachmentClaims); err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
				return RecordBatchUpdatePreview{}, err
			}
			item.Allowed, item.Code, item.Message = false, domain.Code, domain.Message
			preview.CanApply = false
		}
		preview.Items = append(preview.Items, item)
	}
	if preview.CanApply {
		preview.PreviewHash = hex.EncodeToString(plan.digest[:])
	}
	return preview, tx.Commit()
}

func (s *Store) ApplyRecordBatchNodeAction(ctx context.Context, actor Principal, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdateResult, error) {
	if actor.IsApplication() {
		return RecordBatchUpdateResult{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
	if err != nil {
		return RecordBatchUpdateResult{}, err
	}
	if input.PreviewHash != hex.EncodeToString(plan.digest[:]) {
		return RecordBatchUpdateResult{}, conflict("invalid_record_batch_preview", "批量节点操作内容或修订号已变化，请重新预检")
	}
	if input.IdempotencyKey != "" && !configIdentifier.MatchString(input.IdempotencyKey) {
		return RecordBatchUpdateResult{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	var result RecordBatchUpdateResult
	err = s.write(ctx, actor, projectID, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if input.IdempotencyKey != "" {
			replayed, err := access.replayRecordBatchUpdate(ctx, recordBatchNodeActionOperation, input.IdempotencyKey, plan.digest, &result)
			if err != nil || replayed {
				return err
			}
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		// Check access and dependencies on the original graph before any node mutation.
		attachmentClaims := make(map[string]string)
		for _, row := range plan.items {
			if err := access.previewRecordNodeBatchAction(ctx, revision, row.ID, row.NodeID, row.RecordNodeActionInput, attachmentClaims); err != nil {
				return err
			}
		}
		ids := make([]string, 0, len(plan.items))
		for _, row := range plan.items {
			if err := access.applyRecordNodeBatchAction(ctx, revision, row.ID, row.NodeID, row.RecordNodeActionInput); err != nil {
				return err
			}
			ids = append(ids, row.ID)
		}
		// Reconciliation in a later action may update an earlier selected record.
		items, err := queryRows(ctx, tx, func(row scanner) (RecordBatchUpdateItem, error) {
			var item RecordBatchUpdateItem
			err := row.Scan(&item.ID, &item.Revision)
			return item, err
		}, `SELECT id, revision FROM records
			WHERE (tenant_id, project_id) = ($1, $2) AND id = ANY($3::uuid[])
			ORDER BY id`, actor.TenantID, projectID, ids)
		if err != nil {
			return err
		}
		if len(items) != len(ids) {
			return invisibleRecord()
		}
		if err := access.requireRecordBatchUpdateVisibility(ctx, recordBatchNodeActionOperation, items); err != nil {
			return err
		}
		result = RecordBatchUpdateResult{ConfigRevision: revision, Items: items}
		if input.IdempotencyKey != "" {
			return access.storeRecordBatchUpdateReceipt(ctx, recordBatchNodeActionOperation, input.IdempotencyKey, plan.digest, result)
		}
		return nil
	})
	if err != nil {
		return RecordBatchUpdateResult{}, err
	}
	return result, nil
}
