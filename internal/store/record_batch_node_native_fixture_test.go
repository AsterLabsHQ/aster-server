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

type recordBatchNodeActionPlanForTest struct {
	items  []RecordBatchNodeActionItem
	digest [sha256.Size]byte
}

func prepareRecordBatchNodeActionsForTest(actor Principal, projectID string, input RecordBatchNodeActionInput) (recordBatchNodeActionPlanForTest, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > 50 {
		return recordBatchNodeActionPlanForTest{}, invalid("invalid_record_batch_node_action", "须提供有效的配置修订号和 1 至 50 条工作项")
	}
	items := slices.Clone(input.Items)
	slices.SortFunc(items, func(a, b RecordBatchNodeActionItem) int { return strings.Compare(a.ID, b.ID) })
	for i := range items {
		item := &items[i]
		if !ValidWorkItemID(item.ID) || !configIdentifier.MatchString(item.NodeID) || (i > 0 && item.ID == items[i-1].ID) {
			return recordBatchNodeActionPlanForTest{}, invalid("invalid_record_batch_node_action", "须提供有效的工作项和节点标识，每个工作项只可提交一次")
		}
		if item.Action != "confirm" && item.Action != "return" {
			return recordBatchNodeActionPlanForTest{}, invalid("invalid_record_batch_node_action", "批量节点操作只支持确认或退回")
		}
		item.Reason = strings.TrimSpace(item.Reason)
		if item.Action == "confirm" && len(item.Values) == 0 {
			item.Values = nil
		}
		if err := validateRecordNodeAction(item.RecordNodeActionInput); err != nil {
			return recordBatchNodeActionPlanForTest{}, err
		}
		if len(item.Values) > 80 {
			return recordBatchNodeActionPlanForTest{}, invalid("invalid_fields", "每条工作项的节点表单最多可提交 80 个字段")
		}
		for id := range item.Values {
			if !configIdentifier.MatchString(id) {
				return recordBatchNodeActionPlanForTest{}, invalid("invalid_fields", "字段标识无效")
			}
		}
	}
	payload, err := json.Marshal(struct {
		Operation, TenantID, ProjectID, MemberID string
		ConfigRevision                           int64
		Items                                    []RecordBatchNodeActionItem
	}{"batch_node_actions", actor.TenantID, projectID, actor.MemberID, input.ExpectedConfigRevision, items})
	if err != nil {
		return recordBatchNodeActionPlanForTest{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchNodeActionPlanForTest{items: items, digest: sha256.Sum256(payload)}, nil
}

func (s *Store) PreviewNativeRecordBatchNodeActions(ctx context.Context, actor Principal, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActionsForTest(actor, projectID, input)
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

func (s *Store) ApplyNativeRecordBatchNodeActions(ctx context.Context, actor Principal, projectID string, input RecordBatchNodeActionInput) error {
	ctx = s.withNotificationWriter(ctx)
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActionsForTest(actor, projectID, input)
	if err != nil {
		return err
	}
	if input.PreviewHash != hex.EncodeToString(plan.digest[:]) {
		return conflict("invalid_record_batch_preview", "批量节点操作内容或修订号已变化，请重新预检")
	}
	return s.write(ctx, actor, projectID, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		// Exercise the native checks and writes in one transaction.
		attachmentClaims := make(map[string]string)
		for _, row := range plan.items {
			if err := access.previewRecordNodeBatchAction(ctx, revision, row.ID, row.NodeID, row.RecordNodeActionInput, attachmentClaims); err != nil {
				return err
			}
		}
		for _, row := range plan.items {
			if err := access.applyRecordNodeBatchAction(ctx, revision, row.ID, row.NodeID, row.RecordNodeActionInput); err != nil {
				return err
			}
		}
		return nil
	})
}
