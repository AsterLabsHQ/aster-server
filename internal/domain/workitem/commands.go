package workitem

import "ones.local/backend/internal/workitemkit"

// Command types exposed by the workitem write surface.
type (
	CreateWorkItemInput             = workitemkit.CreateWorkItemInput
	CreateRecordTaskTemplateInput   = workitemkit.CreateRecordTaskTemplateInput
	TaskTemplateItemAssignments     = workitemkit.TaskTemplateItemAssignments
	UpdateWorkItemInput             = workitemkit.UpdateWorkItemInput
	RecordRecycleBinEntry           = workitemkit.RecordRecycleBinEntry
	RecordRecycleBinPage            = workitemkit.RecordRecycleBinPage
	WorkItemBatchItem               = workitemkit.WorkItemBatchItem
	WorkItemBatchResult             = workitemkit.WorkItemBatchResult
	RecordBatchUpdateInput          = workitemkit.RecordBatchUpdateInput
	RecordBatchUpdatePreview        = workitemkit.RecordBatchUpdatePreview
	RecordBatchUpdatePreviewItem    = workitemkit.RecordBatchUpdatePreviewItem
	RecordBatchTransitionInput      = workitemkit.RecordBatchTransitionInput
	RecordBatchTransitionItem       = workitemkit.RecordBatchTransitionItem
	RecordBatchLifecycleInput       = workitemkit.RecordBatchLifecycleInput
	RecordBatchLifecyclePreview     = workitemkit.RecordBatchLifecyclePreview
	RecordBatchLifecyclePreviewItem = workitemkit.RecordBatchLifecyclePreviewItem
	RecordBatchLifecycleResult      = workitemkit.RecordBatchLifecycleResult
	RecordNodeActionInput           = workitemkit.RecordNodeActionInput
	RecordBatchNodeActionInput      = workitemkit.RecordBatchNodeActionInput
	RecordBatchNodeActionItem       = workitemkit.RecordBatchNodeActionItem
	RecordNodeIntentReceipt         = workitemkit.RecordNodeIntentReceipt
	RecordNodeFlow                  = workitemkit.RecordNodeFlow
	RecordNodeRevision              = workitemkit.RecordNodeRevision
	SetRecordNodeAssigneesInput     = workitemkit.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationInput    = workitemkit.RecordWorkflowMigrationInput
	RecordWorkflowMigrationPreview  = workitemkit.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult   = workitemkit.RecordWorkflowMigrationResult
	RecordWorkflowMigrationOutcome  = workitemkit.RecordWorkflowMigrationOutcome
)
