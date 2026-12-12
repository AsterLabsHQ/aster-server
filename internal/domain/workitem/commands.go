package workitem

import "ones.local/backend/internal/contracts/workitemcontract"

// Command types exposed by the workitem write surface.
type (
	CreateWorkItemInput             = workitemcontract.CreateWorkItemInput
	CreateRecordTaskTemplateInput   = workitemcontract.CreateRecordTaskTemplateInput
	TaskTemplateItemAssignments     = workitemcontract.TaskTemplateItemAssignments
	UpdateWorkItemInput             = workitemcontract.UpdateWorkItemInput
	RecordRecycleBinEntry           = workitemcontract.RecordRecycleBinEntry
	RecordRecycleBinPage            = workitemcontract.RecordRecycleBinPage
	WorkItemBatchItem               = workitemcontract.WorkItemBatchItem
	WorkItemBatchResult             = workitemcontract.WorkItemBatchResult
	RecordBatchUpdateInput          = workitemcontract.RecordBatchUpdateInput
	RecordBatchUpdatePreview        = workitemcontract.RecordBatchUpdatePreview
	RecordBatchUpdatePreviewItem    = workitemcontract.RecordBatchUpdatePreviewItem
	RecordBatchTransitionInput      = workitemcontract.RecordBatchTransitionInput
	RecordBatchTransitionItem       = workitemcontract.RecordBatchTransitionItem
	RecordBatchLifecycleInput       = workitemcontract.RecordBatchLifecycleInput
	RecordBatchLifecyclePreview     = workitemcontract.RecordBatchLifecyclePreview
	RecordBatchLifecyclePreviewItem = workitemcontract.RecordBatchLifecyclePreviewItem
	RecordBatchLifecycleResult      = workitemcontract.RecordBatchLifecycleResult
	RecordNodeActionInput           = workitemcontract.RecordNodeActionInput
	RecordBatchNodeActionInput      = workitemcontract.RecordBatchNodeActionInput
	RecordBatchNodeActionItem       = workitemcontract.RecordBatchNodeActionItem
	RecordNodeIntentReceipt         = workitemcontract.RecordNodeIntentReceipt
	RecordNodeFlow                  = workitemcontract.RecordNodeFlow
	RecordNodeRevision              = workitemcontract.RecordNodeRevision
	SetRecordNodeAssigneesInput     = workitemcontract.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationInput    = workitemcontract.RecordWorkflowMigrationInput
	RecordWorkflowMigrationPreview  = workitemcontract.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult   = workitemcontract.RecordWorkflowMigrationResult
	RecordWorkflowMigrationOutcome  = workitemcontract.RecordWorkflowMigrationOutcome
)
