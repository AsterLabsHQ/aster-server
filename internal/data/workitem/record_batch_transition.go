package workitem

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const recordBatchTransitionOperation = "batch_transition_records"

func prepareRecordBatchTransition(actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (recordBatchUpdatePlan, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return recordBatchUpdatePlan{}, invalid("invalid_record_batch_transition", "须提供有效的配置修订号和 1 至 50 条工作项")
	}
	items := slices.Clone(input.Items)
	slices.SortFunc(items, func(a, b RecordBatchTransitionItem) int { return strings.Compare(a.ID, b.ID) })
	entries := make([]recordBatchUpdateEntry, 0, len(items))
	for i := range items {
		item := &items[i]
		if !item.Revision.Valid() || !workitembiz.ConfigIdentifier.MatchString(item.ID) || (i != 0 && items[i-1].ID == item.ID) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_transition", "工作项标识须有效且不重复，须提供有效的工作项修订号")
		}
		if !workitembiz.ConfigIdentifier.MatchString(item.Status) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_transition", "请选择有效的目标状态")
		}
		if len(item.TransitionValues) > 80 {
			return recordBatchUpdatePlan{}, invalid("invalid_fields", "每条工作项的流转表单最多可提交 80 个字段")
		}
		for id := range item.TransitionValues {
			if !workitembiz.ConfigIdentifier.MatchString(id) {
				return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段标识无效")
			}
		}
		if len(item.TransitionValues) == 0 {
			item.TransitionValues = nil
		}
		update, err := normalizeRecordUpdateInput(actor, workitemtx.UpdateRecordTxInput{
			ExpectedConfigRevision: &input.ExpectedConfigRevision,
			Status:                 &item.Status,
			TransitionValues:       item.TransitionValues,
		}, true)
		if err != nil {
			return recordBatchUpdatePlan{}, err
		}
		update.batch = true
		update.workItemRevision = item.Revision
		entries = append(entries, recordBatchUpdateEntry{id: item.ID, update: update})
	}
	payload, err := json.Marshal(struct {
		Operation, TenantID, ProjectID, MemberID string
		ConfigRevision                           int64
		Items                                    []RecordBatchTransitionItem
	}{recordBatchTransitionOperation, actor.TenantID(), projectID, actor.MemberID(), input.ExpectedConfigRevision, items})
	if err != nil {
		return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchUpdatePlan{items: entries, configRevision: input.ExpectedConfigRevision,
		operation: recordBatchTransitionOperation, digest: sha256.Sum256(payload)}, nil
}

// PreviewRecordBatchTransition dry-runs a batch status transition.
func (s *Service) PreviewRecordBatchTransition(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return workitembiz.RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchTransition(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	return s.previewRecordBatchUpdate(ctx, actor, projectID, plan)
}

// ApplyRecordBatchTransition applies a previewed batch status transition.
func (s *Service) ApplyRecordBatchTransition(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.WorkItemBatchResult, error) {
	if actor.IsApplication() {
		return workitembiz.WorkItemBatchResult{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchTransition(actor, projectID, input)
	if err != nil {
		return workitembiz.WorkItemBatchResult{}, err
	}
	return s.applyRecordBatchUpdate(ctx, actor, projectID, plan, input.PreviewHash, input.IdempotencyKey)
}
