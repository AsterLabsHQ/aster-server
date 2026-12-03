package store

import (
	"crypto/sha256"
	"encoding/json"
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
