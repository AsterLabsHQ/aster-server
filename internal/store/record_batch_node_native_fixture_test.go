package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
)

func (s *Store) PreviewNativeRecordBatchNodeActions(ctx context.Context, actor Principal, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error) {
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

func (s *Store) ApplyNativeRecordBatchNodeActions(ctx context.Context, actor Principal, projectID string, input RecordBatchNodeActionInput) error {
	ctx = s.withNotificationWriter(ctx)
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchNodeActions(actor, projectID, input)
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
