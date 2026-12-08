package store

import "ones.local/backend/internal/workitemkit"

// Work-item command transport types owned by the workitem domain contracts.
type (
	WorkItemBatchItem                   = workitemkit.WorkItemBatchItem
	WorkItemBatchResult                 = workitemkit.WorkItemBatchResult
	RecordBatchUpdatePreviewItem        = workitemkit.RecordBatchUpdatePreviewItem
	RecordBatchUpdatePreview            = workitemkit.RecordBatchUpdatePreview
	RecordBatchTransitionItem           = workitemkit.RecordBatchTransitionItem
	RecordBatchTransitionInput          = workitemkit.RecordBatchTransitionInput
	RecordBatchLifecycleInput           = workitemkit.RecordBatchLifecycleInput
	RecordBatchLifecyclePreviewItem     = workitemkit.RecordBatchLifecyclePreviewItem
	RecordBatchLifecyclePreview         = workitemkit.RecordBatchLifecyclePreview
	RecordBatchLifecycleResult          = workitemkit.RecordBatchLifecycleResult
	RecordNodeActionInput               = workitemkit.RecordNodeActionInput
	RecordBatchNodeActionItem           = workitemkit.RecordBatchNodeActionItem
	RecordBatchNodeActionInput          = workitemkit.RecordBatchNodeActionInput
	RecordNodeIntentReceipt             = workitemkit.RecordNodeIntentReceipt
	SetRecordNodeAssigneesInput         = workitemkit.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationNodeMapping  = workitemkit.RecordWorkflowMigrationNodeMapping
	RecordWorkflowMigrationRoleMapping  = workitemkit.RecordWorkflowMigrationRoleMapping
	RecordWorkflowMigrationRecordInput  = workitemkit.RecordWorkflowMigrationRecordInput
	RecordWorkflowMigrationGroupMapping = workitemkit.RecordWorkflowMigrationGroupMapping
	RecordWorkflowMigrationInput        = workitemkit.RecordWorkflowMigrationInput
	RecordWorkflowMigrationOption       = workitemkit.RecordWorkflowMigrationOption
	RecordWorkflowMigrationNodeChange   = workitemkit.RecordWorkflowMigrationNodeChange
	RecordWorkflowMigrationRoleChange   = workitemkit.RecordWorkflowMigrationRoleChange
	RecordWorkflowMigrationItem         = workitemkit.RecordWorkflowMigrationItem
	RecordWorkflowMigrationGroup        = workitemkit.RecordWorkflowMigrationGroup
	RecordWorkflowMigrationPreview      = workitemkit.RecordWorkflowMigrationPreview
	TaskTemplateItemAssignments         = workitemkit.TaskTemplateItemAssignments
	CreateRecordTaskTemplateInput       = workitemkit.CreateRecordTaskTemplateInput
)
