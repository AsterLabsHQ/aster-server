package workitem

import workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"

// Command types exposed by the workitem write surface.
type (
	CreateWorkItemInput            = workitemmodel.CreateWorkItemInput
	UpdateWorkItemInput            = workitemmodel.UpdateWorkItemInput
	RecordRecycleBinEntry          = workitemmodel.RecordRecycleBinEntry
	RecordRecycleBinPage           = workitemmodel.RecordRecycleBinPage
	WorkItemBatchResult            = workitemmodel.WorkItemBatchResult
	RecordBatchUpdateInput         = workitemmodel.RecordBatchUpdateInput
	RecordBatchUpdateItem          = workitemmodel.RecordBatchUpdateItem
	RecordBatchFieldError          = workitemmodel.RecordBatchFieldError
	RecordBatchUpdatePreview       = workitemmodel.RecordBatchUpdatePreview
	RecordBatchTransitionInput     = workitemmodel.RecordBatchTransitionInput
	RecordPlacement                = workitemmodel.RecordPlacement
	RecordBatchInput               = workitemmodel.RecordBatchInput
	RecordBatchChanges             = workitemmodel.RecordBatchChanges
	RecordBatch                    = workitemmodel.RecordBatch
	RecordBatchList                = workitemmodel.RecordBatchList
	RecordBatchRejection           = workitemmodel.RecordBatchRejection
	RecordBatchRejectionList       = workitemmodel.RecordBatchRejectionList
	RecordRankInput                = workitemmodel.RecordRankInput
	RecordCapabilities             = workitemmodel.RecordCapabilities
	RecordCapabilityItem           = workitemmodel.RecordCapabilityItem
	RecordTransitionTargets        = workitemmodel.RecordTransitionTargets
	RecordTransitionTargetItem     = workitemmodel.RecordTransitionTargetItem
	RecordTransitionTarget         = workitemmodel.RecordTransitionTarget
	RecordNodeTarget               = workitemmodel.RecordNodeTarget
	RecordNodeReference            = workitemmodel.RecordNodeReference
	RecordBatchLifecycleInput      = workitemmodel.RecordBatchLifecycleInput
	RecordBatchLifecyclePreview    = workitemmodel.RecordBatchLifecyclePreview
	RecordBatchLifecycleResult     = workitemmodel.RecordBatchLifecycleResult
	RecordNodeActionInput          = workitemmodel.RecordNodeActionInput
	RecordBatchNodeActionInput     = workitemmodel.RecordBatchNodeActionInput
	RecordNodeIntentReceipt        = workitemmodel.RecordNodeIntentReceipt
	RecordNodeFlow                 = workitemmodel.RecordNodeFlow
	RecordNodeSubmission           = workitemmodel.RecordNodeSubmission
	SetRecordNodeAssigneesInput    = workitemmodel.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationInput   = workitemmodel.RecordWorkflowMigrationInput
	RecordWorkflowMigrationPreview = workitemmodel.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult  = workitemmodel.RecordWorkflowMigrationResult
	RecordWorkflowMigrationOutcome = workitemmodel.RecordWorkflowMigrationOutcome
)

const (
	RecordBatchUpdate     = workitemmodel.RecordBatchUpdate
	RecordBatchTransition = workitemmodel.RecordBatchTransition
	RecordBatchArchive    = workitemmodel.RecordBatchArchive
	RecordBatchDelete     = workitemmodel.RecordBatchDelete
)
