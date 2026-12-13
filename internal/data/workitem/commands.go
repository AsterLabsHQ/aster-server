package workitem

import workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"

type (
	CreateRecordTaskTemplateInput   = workitemmodel.CreateRecordTaskTemplateInput
	TaskTemplateItemAssignments     = workitemmodel.TaskTemplateItemAssignments
	WorkItemBatchItem               = workitemmodel.WorkItemBatchItem
	RecordBatchUpdatePreviewItem    = workitemmodel.RecordBatchUpdatePreviewItem
	RecordBatchTransitionItem       = workitemmodel.RecordBatchTransitionItem
	RecordBatchLifecyclePreviewItem = workitemmodel.RecordBatchLifecyclePreviewItem
	RecordBatchNodeActionItem       = workitemmodel.RecordBatchNodeActionItem
	RecordNodeRevision              = workitemmodel.RecordNodeRevision
)
