package workitem

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/files"
)

// Repo defines the work item operations.
type Repo interface {
	RecordComments(context.Context, Actor, string, string, RecordPageQuery) (RecordCommentPage, error)
	QueryRecordComments(context.Context, Actor, string, string, RecordCommentQuery) (RecordCommentPage, error)
	RecordComment(context.Context, Actor, string, string, string) (RecordComment, error)
	CreateRecordComment(context.Context, Actor, string, string, CreateRecordCommentInput, string) (RecordComment, error)
	UpdateRecordComment(context.Context, Actor, string, string, string, UpdateRecordCommentInput) (RecordComment, error)
	DeleteRecordComment(context.Context, Actor, string, string, string, int64) error
	SetRecordCommentReaction(context.Context, Actor, string, string, string, string, bool) ([]RecordCommentReaction, error)
	RecordFollowers(context.Context, Actor, string, string, RecordPageQuery) (RecordFollowerPage, error)
	SetRecordFollower(context.Context, Actor, string, string, string, bool) error
	FollowedRecords(context.Context, Actor, FollowedRecordQuery) (FollowedRecordPage, error)
	CreateFileUpload(context.Context, Actor, string, files.CreateInput, string) (files.Upload, error)
	GetFileUpload(context.Context, Actor, string, string) (files.Upload, error)
	CancelFileUpload(context.Context, Actor, string, string) error
	SignFileUploadParts(context.Context, Actor, string, string, []files.PartInput) ([]files.SignedPart, error)
	CompleteFileUpload(context.Context, Actor, string, string, []files.CompletedPart) (files.Upload, error)
	DownloadWorkItemAttachment(context.Context, Actor, string, string, string) (WorkItemAttachmentDownload, error)
	ProjectRoleDefaultBindings(context.Context, Actor, string) (ProjectRoleDefaultBindings, error)
	ReplaceProjectRoleDefaultBindings(context.Context, Actor, string, ReplaceProjectRoleDefaultBindingsInput) (ProjectRoleDefaultBindings, error)
	ListRecordLinks(context.Context, Actor, string, string, RecordLinkQueryInput) (RecordLinkPage, error)
	CreateLink(context.Context, Actor, string, CreateLinkInput) (Link, error)
	DeleteLink(context.Context, Actor, string, Link) error
	ReplaceLink(context.Context, Actor, string, string, ReplaceLinkInput, string) (Link, error)
	DevelopmentLinks(context.Context, Actor, string, string) ([]DevelopmentLink, error)
	ReportDevelopmentLink(context.Context, Actor, string, DevelopmentLinkInput) (DevelopmentLinkReport, error)
	DeleteDevelopmentLink(context.Context, Actor, string, string, string) error
	ListRecordLinkCandidates(context.Context, Actor, string, string, RecordLinkCandidateQuery) (RecordLinkCandidatePage, error)
	LocalRelatedViewCreateOptions(context.Context, Actor, string, string, string, string) (RecordLinkViewCreateOptions, error)
	PreviewLocalRelatedViewAttach(context.Context, Actor, string, string, RecordLinkViewAttachGuard, []string) (RelatedViewAttachPreview, error)
	ConfirmLocalRelatedViewAttach(context.Context, Actor, string, string, RecordLinkViewAttachGuard, []string, string) ([]Link, error)
	CreateRecordLinkFromView(context.Context, Actor, string, string, CreateRecordLinkFromViewInput) (Link, error)
	BatchCreateRecordLinksFromView(context.Context, Actor, string, string, RecordLinkViewAttachGuard, []string) ([]Link, error)
	ReadRecordRelatedView(context.Context, Actor, string, string, string, RecordPageQuery) (RecordRelatedViewPage, error)
	QueryRecordRelatedView(context.Context, Actor, string, string, string, RecordRelatedViewQuery) (RecordRelatedViewPage, error)
	Workspace(context.Context, Actor, string) (Workspace, error)
	Record(context.Context, Actor, string, string) (Record, error)
	ProjectRecordSchema(context.Context, Actor, string) (ProjectRecordSchema, error)
	CreateRecordForm(context.Context, Actor, string, string) (RecordForm, error)
	RecordDetailForm(context.Context, Actor, string, string) (RecordForm, error)
	RecordRollups(context.Context, Actor, string, string) (RecordRollups, error)
	ArchivedRecords(context.Context, Actor, string, RecordPageQuery) (ArchivedRecordPage, error)
	RecordHistory(context.Context, Actor, string, string, RecordPageQuery) (RecordHistoryPage, error)
	CreateWorkItem(context.Context, Actor, string, CreateWorkItemInput, string) (Record, error)
	CopyWorkItem(context.Context, Actor, string, string, CopyWorkItemInput, string) (CopyWorkItemResult, error)
	UpdateWorkItem(context.Context, Actor, string, string, UpdateWorkItemInput) (Record, error)
	UpdateRecordFieldGroup(context.Context, Actor, string, string, UpdateRecordFieldGroupInput) (Record, error)
	SetRecordArchived(context.Context, Actor, string, string, WorkItemRevision, bool) (Record, error)
	TerminateRecord(context.Context, Actor, string, string, TerminateRecordInput) (Record, error)
	ResumeRecord(context.Context, Actor, string, string, ResumeRecordInput) (Record, error)
	FreezeRecord(context.Context, Actor, string, string, FreezeRecordInput) (Record, error)
	UnfreezeRecord(context.Context, Actor, string, string, UnfreezeRecordInput) (Record, error)
	DeleteRecord(context.Context, Actor, string, string, WorkItemRevision) error
	RecordRecycleBin(context.Context, Actor, string, RecordPageQuery) (RecordRecycleBinPage, error)
	RestoreRecordFromRecycleBin(context.Context, Actor, string, string, WorkItemRevision) (RecordRecycleBinEntry, error)
	PreviewRecordBatchUpdate(context.Context, Actor, string, RecordBatchUpdateInput) (RecordBatchUpdatePreview, error)
	ApplyRecordBatchUpdate(context.Context, Actor, string, RecordBatchUpdateInput) (WorkItemBatchResult, error)
	PreviewRecordBatchTransition(context.Context, Actor, string, RecordBatchTransitionInput) (RecordBatchUpdatePreview, error)
	ApplyRecordBatchTransition(context.Context, Actor, string, RecordBatchTransitionInput) (WorkItemBatchResult, error)
	RankRecords(context.Context, Actor, string, RecordRankInput) error
	PreviewRecordBatchLifecycle(context.Context, Actor, string, RecordBatchLifecycleInput) (RecordBatchLifecyclePreview, error)
	ApplyRecordBatchLifecycle(context.Context, Actor, string, RecordBatchLifecycleInput) (RecordBatchLifecycleResult, error)
	PreviewRecordNodeIntentBatch(context.Context, Actor, string, RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error)
	EnqueueRecordNodeIntentBatch(context.Context, Actor, string, RecordBatchNodeActionInput) (RecordNodeIntentReceipt, error)
	RecordNodeSubmissionFlow(context.Context, Actor, string, string) (RecordNodeFlow, error)
	EnqueueRecordNodeIntent(context.Context, Actor, string, string, string, string, RecordNodeActionInput) (RecordNodeIntentReceipt, error)
	EnqueueRecordNodeNotificationIntent(context.Context, Actor, string, string, string, string, string, RecordNodeActionInput) (RecordNodeIntentReceipt, error)
	WithdrawRecordNodeIntent(context.Context, Actor, string, string) (RecordNodeIntentReceipt, error)
	SetRecordNodeAssignees(context.Context, Actor, string, string, string, SetRecordNodeAssigneesInput) (RecordNodeFlow, error)
	PreviewRecordWorkflowMigration(context.Context, Actor, string, RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, error)
	ApplyRecordWorkflowMigration(context.Context, Actor, string, RecordWorkflowMigrationInput, string) (RecordWorkflowMigrationResult, error)
	PreviewRecordTypeChange(context.Context, Actor, string, string, RecordTypeChangeInput) (RecordTypeChangePreview, error)
	ChangeRecordType(context.Context, Actor, string, string, RecordTypeChangeInput, string) (Record, error)
	PreviewRecordMove(context.Context, Actor, string, string, RecordMoveInput) (RecordMovePreview, error)
	MoveRecord(context.Context, Actor, string, string, RecordMoveInput, WorkItemRevision, string, string) (Record, error)
	MoveSprintItems(context.Context, Actor, string, string, MoveSprintItemsInput) (MoveSprintItemsResult, error)
}

// PresetRepo keeps saved form changes independent of work-item mutations.
type PresetRepo interface {
	CreateRecordPreset(context.Context, Actor, string, CreateRecordPresetInput) (RecordPreset, error)
	UpdateRecordPreset(context.Context, Actor, string, string, UpdateRecordPresetInput) (RecordPreset, error)
	DeleteRecordPreset(context.Context, Actor, string, string, int64) error
}

// BatchRepo keeps background jobs separate from synchronous previews and updates.
type BatchRepo interface {
	CreateRecordBatch(context.Context, Actor, string, RecordBatchInput) (RecordBatch, error)
	CreateMemberHandover(context.Context, Actor, string, MemberHandoverInput) (RecordBatch, error)
	RecordBatches(context.Context, Actor, string) (RecordBatchList, error)
	RecordBatch(context.Context, Actor, string, string) (RecordBatch, error)
	RecordBatchRejections(context.Context, Actor, string, string) (RecordBatchRejectionList, error)
	CancelRecordBatch(context.Context, Actor, string, string) (RecordBatch, error)
}

// SelectionReader checks an explicit selection without granting batch writes.
type SelectionReader interface {
	RecordTransitionTargets(context.Context, Actor, string, []string) (RecordTransitionTargets, error)
	RecordCapabilities(context.Context, Actor, string, []string) (RecordCapabilities, error)
	RecordAttachments(context.Context, Actor, string, []string) ([]RecordAttachments, error)
}

// AgentToolRepo limits member and run tools to the operations they expose.
type AgentToolRepo interface {
	Record(context.Context, Actor, string, string) (Record, error)
	RecordDetailForm(context.Context, Actor, string, string) (RecordForm, error)
	RecordComments(context.Context, Actor, string, string, RecordPageQuery) (RecordCommentPage, error)
	CreateRecordComment(context.Context, Actor, string, string, CreateRecordCommentInput, string) (RecordComment, error)
	UpdateWorkItem(context.Context, Actor, string, string, UpdateWorkItemInput) (Record, error)
	CommentAsAgent(ctx context.Context, run AgentRun, body, idempotencyKey string) (RecordComment, error)
	UpdateAsAgent(ctx context.Context, run AgentRun, input AgentUpdateInput) (WorkItemRevision, error)
}
