package workitem

import workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"

// Command types exposed by the workitem write surface.
type (
	CreateWorkItemInput                 = workitemmodel.CreateWorkItemInput
	CopyWorkItemInput                   = workitemmodel.CopyWorkItemInput
	CopyWorkItemResult                  = workitemmodel.CopyWorkItemResult
	UpdateWorkItemInput                 = workitemmodel.UpdateWorkItemInput
	UpdateRecordFieldGroupInput         = workitemmodel.UpdateRecordFieldGroupInput
	RecordRecycleBinEntry               = workitemmodel.RecordRecycleBinEntry
	RecordRecycleBinPage                = workitemmodel.RecordRecycleBinPage
	WorkItemBatchResult                 = workitemmodel.WorkItemBatchResult
	RecordBatchUpdateInput              = workitemmodel.RecordBatchUpdateInput
	RecordBatchUpdateItem               = workitemmodel.RecordBatchUpdateItem
	RecordBatchFieldChange              = workitemmodel.RecordBatchFieldChange
	RecordBatchAssigneeChange           = workitemmodel.RecordBatchAssigneeChange
	RecordBatchSprint                   = workitemmodel.RecordBatchSprint
	RecordBatchFieldError               = workitemmodel.RecordBatchFieldError
	RecordBatchUpdatePreview            = workitemmodel.RecordBatchUpdatePreview
	RecordBatchTransitionInput          = workitemmodel.RecordBatchTransitionInput
	RecordPlacement                     = workitemmodel.RecordPlacement
	RecordBatchInput                    = workitemmodel.RecordBatchInput
	RecordBatchChanges                  = workitemmodel.RecordBatchChanges
	RecordBatch                         = workitemmodel.RecordBatch
	RecordBatchList                     = workitemmodel.RecordBatchList
	RecordBatchRejection                = workitemmodel.RecordBatchRejection
	RecordBatchRejectionList            = workitemmodel.RecordBatchRejectionList
	MemberHandoverInput                 = workitemmodel.MemberHandoverInput
	RecordRankInput                     = workitemmodel.RecordRankInput
	RecordCapabilities                  = workitemmodel.RecordCapabilities
	RecordCapabilityItem                = workitemmodel.RecordCapabilityItem
	RecordAttachment                    = workitemmodel.RecordAttachment
	RecordAttachments                   = workitemmodel.RecordAttachments
	RecordTransitionTargets             = workitemmodel.RecordTransitionTargets
	RecordTransitionTargetItem          = workitemmodel.RecordTransitionTargetItem
	RecordTransitionTarget              = workitemmodel.RecordTransitionTarget
	RecordNodeTarget                    = workitemmodel.RecordNodeTarget
	RecordNodeReference                 = workitemmodel.RecordNodeReference
	RecordBatchLifecycleInput           = workitemmodel.RecordBatchLifecycleInput
	RecordBatchLifecyclePreview         = workitemmodel.RecordBatchLifecyclePreview
	RecordBatchLifecycleResult          = workitemmodel.RecordBatchLifecycleResult
	RecordNodeActionInput               = workitemmodel.RecordNodeActionInput
	RecordBatchNodeActionInput          = workitemmodel.RecordBatchNodeActionInput
	RecordNodeIntentReceipt             = workitemmodel.RecordNodeIntentReceipt
	RecordNodeFlow                      = workitemmodel.RecordNodeFlow
	SetRecordNodeAssigneesInput         = workitemmodel.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationInput        = workitemmodel.RecordWorkflowMigrationInput
	RecordWorkflowMigrationPreview      = workitemmodel.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult       = workitemmodel.RecordWorkflowMigrationResult
	RecordWorkflowMigrationOutcome      = workitemmodel.RecordWorkflowMigrationOutcome
	RecordTypeChangeFieldMapping        = workitemmodel.RecordTypeChangeFieldMapping
	RecordTypeChangeInput               = workitemmodel.RecordTypeChangeInput
	RecordTypeChangeFieldMappingPreview = workitemmodel.RecordTypeChangeFieldMappingPreview
	RecordTypeChangeDroppedLink         = workitemmodel.RecordTypeChangeDroppedLink
	RecordTypeChangePreview             = workitemmodel.RecordTypeChangePreview
	RecordMoveOptionMapping             = workitemmodel.RecordMoveOptionMapping
	RecordMoveInput                     = workitemmodel.RecordMoveInput
	RecordMoveTargetType                = workitemmodel.RecordMoveTargetType
	RecordMoveDroppedOption             = workitemmodel.RecordMoveDroppedOption
	RecordMoveStaysBehind               = workitemmodel.RecordMoveStaysBehind
	RecordMovePreview                   = workitemmodel.RecordMovePreview
	TerminateRecordInput                = workitemmodel.TerminateRecordInput
	ResumeRecordInput                   = workitemmodel.ResumeRecordInput
	FreezeRecordInput                   = workitemmodel.FreezeRecordInput
	UnfreezeRecordInput                 = workitemmodel.UnfreezeRecordInput
	MoveSprintItemsInput                = workitemmodel.MoveSprintItemsInput
	MoveSprintItemsSkipped              = workitemmodel.MoveSprintItemsSkipped
	MoveSprintItemsResult               = workitemmodel.MoveSprintItemsResult
	CreateRecordPresetInput             = workitemmodel.CreateRecordPresetInput
	DevelopmentLinkInput                = workitemmodel.DevelopmentLinkInput
	UpdateRecordPresetInput             = workitemmodel.UpdateRecordPresetInput
)

const (
	MaxCopySubtasks            = workitemmodel.MaxCopySubtasks
	MaxMoveComments            = workitemmodel.MaxMoveComments
	RecordBatchUpdate          = workitemmodel.RecordBatchUpdate
	RecordBatchTransition      = workitemmodel.RecordBatchTransition
	RecordBatchArchive         = workitemmodel.RecordBatchArchive
	RecordBatchDelete          = workitemmodel.RecordBatchDelete
	RecordCapabilityChangeType = workitemmodel.RecordCapabilityChangeType
	RecordCapabilityTerminate  = workitemmodel.RecordCapabilityTerminate
	RecordCapabilityResume     = workitemmodel.RecordCapabilityResume
	RecordCapabilityFreeze     = workitemmodel.RecordCapabilityFreeze
	RecordCapabilityUnfreeze   = workitemmodel.RecordCapabilityUnfreeze
	RecordFieldGroupAppend     = workitemmodel.RecordFieldGroupAppend
	RecordFieldGroupReplace    = workitemmodel.RecordFieldGroupReplace
	RecordFieldGroupRemove     = workitemmodel.RecordFieldGroupRemove
)
