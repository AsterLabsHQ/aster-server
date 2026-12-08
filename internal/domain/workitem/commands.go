package workitem

import (
	"context"
	"errors"

	"ones.local/backend/internal/workitemkit"
)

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
	RecordCommandEngine             = workitemkit.RecordCommandEngine
)

var errRecordCommandEngineMissing = errors.New("workitem record command engine is not configured")

// WithRecordCommandEngine connects the record command surface to the
// transaction-bound definition-driven record pipeline.
func WithRecordCommandEngine(engine workitemkit.RecordCommandEngine) Option {
	return func(s *Service) { s.commands = engine }
}

// CreateWorkItem creates one work item, replaying an accepted idempotency key.
func (s *Service) CreateWorkItem(ctx context.Context, actor Actor, projectID string, input CreateWorkItemInput, idempotencyKey string) (Record, error) {
	if s.commands.CreateWorkItem == nil {
		return Record{}, errRecordCommandEngineMissing
	}
	return s.commands.CreateWorkItem(ctx, actor, projectID, input, idempotencyKey)
}

// UpdateWorkItem changes one work item guarded by its scoped revision.
func (s *Service) UpdateWorkItem(ctx context.Context, actor Actor, projectID, recordID string, input UpdateWorkItemInput) (Record, error) {
	if s.commands.UpdateWorkItem == nil {
		return Record{}, errRecordCommandEngineMissing
	}
	return s.commands.UpdateWorkItem(ctx, actor, projectID, recordID, input)
}

// SetRecordArchived archives or restores one work item.
func (s *Service) SetRecordArchived(ctx context.Context, actor Actor, projectID, recordID string, revision WorkItemRevision, archived bool) (Record, error) {
	if actor.IsApplication() {
		return Record{}, applicationOperationForbidden()
	}
	if !revision.Valid() {
		return Record{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	if s.commands.SetRecordArchived == nil {
		return Record{}, errRecordCommandEngineMissing
	}
	return s.commands.SetRecordArchived(ctx, actor, projectID, recordID, revision, archived)
}

// DeleteRecord moves one work item and its owned tasks into the recycle bin.
func (s *Service) DeleteRecord(ctx context.Context, actor Actor, projectID, recordID string, revision WorkItemRevision) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if s.commands.DeleteRecord == nil {
		return errRecordCommandEngineMissing
	}
	return s.commands.DeleteRecord(ctx, actor, projectID, recordID, revision)
}

// RecordRecycleBin lists soft-deleted work items the caller may recover.
func (s *Service) RecordRecycleBin(ctx context.Context, actor Actor, projectID string, input RecordPageQuery) (RecordRecycleBinPage, error) {
	if actor.IsApplication() {
		return RecordRecycleBinPage{}, applicationOperationForbidden()
	}
	if s.commands.RecordRecycleBin == nil {
		return RecordRecycleBinPage{}, errRecordCommandEngineMissing
	}
	page, err := s.commands.RecordRecycleBin(ctx, actor, projectID, input)
	if err != nil {
		return RecordRecycleBinPage{}, err
	}
	page.Items = sliceOrEmpty(page.Items)
	return page, nil
}

// RestoreRecordFromRecycleBin recovers one soft-deleted work item.
func (s *Service) RestoreRecordFromRecycleBin(ctx context.Context, actor Actor, projectID, recordID string, revision WorkItemRevision) (RecordRecycleBinEntry, error) {
	if actor.IsApplication() {
		return RecordRecycleBinEntry{}, applicationOperationForbidden()
	}
	if s.commands.RestoreRecordFromRecycleBin == nil {
		return RecordRecycleBinEntry{}, errRecordCommandEngineMissing
	}
	return s.commands.RestoreRecordFromRecycleBin(ctx, actor, projectID, recordID, revision)
}

// PreviewRecordBatchUpdate dry-runs a batch field, assignee, and schedule update.
func (s *Service) PreviewRecordBatchUpdate(ctx context.Context, actor Actor, projectID string, input RecordBatchUpdateInput) (RecordBatchUpdatePreview, error) {
	if s.commands.PreviewRecordBatchUpdate == nil {
		return RecordBatchUpdatePreview{}, errRecordCommandEngineMissing
	}
	return s.commands.PreviewRecordBatchUpdate(ctx, actor, projectID, input)
}

// ApplyRecordBatchUpdate applies a previewed batch update.
func (s *Service) ApplyRecordBatchUpdate(ctx context.Context, actor Actor, projectID string, input RecordBatchUpdateInput) (WorkItemBatchResult, error) {
	if s.commands.ApplyRecordBatchUpdate == nil {
		return WorkItemBatchResult{}, errRecordCommandEngineMissing
	}
	return s.commands.ApplyRecordBatchUpdate(ctx, actor, projectID, input)
}

// PreviewRecordBatchTransition dry-runs a batch status transition.
func (s *Service) PreviewRecordBatchTransition(ctx context.Context, actor Actor, projectID string, input RecordBatchTransitionInput) (RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	if s.commands.PreviewRecordBatchTransition == nil {
		return RecordBatchUpdatePreview{}, errRecordCommandEngineMissing
	}
	return s.commands.PreviewRecordBatchTransition(ctx, actor, projectID, input)
}

// ApplyRecordBatchTransition applies a previewed batch status transition.
func (s *Service) ApplyRecordBatchTransition(ctx context.Context, actor Actor, projectID string, input RecordBatchTransitionInput) (WorkItemBatchResult, error) {
	if actor.IsApplication() {
		return WorkItemBatchResult{}, applicationOperationForbidden()
	}
	if s.commands.ApplyRecordBatchTransition == nil {
		return WorkItemBatchResult{}, errRecordCommandEngineMissing
	}
	return s.commands.ApplyRecordBatchTransition(ctx, actor, projectID, input)
}

// PreviewRecordBatchLifecycle dry-runs a batch archive, restore, delete, or recover.
func (s *Service) PreviewRecordBatchLifecycle(ctx context.Context, actor Actor, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecyclePreview, error) {
	if actor.IsApplication() {
		return RecordBatchLifecyclePreview{}, applicationOperationForbidden()
	}
	if s.commands.PreviewRecordBatchLifecycle == nil {
		return RecordBatchLifecyclePreview{}, errRecordCommandEngineMissing
	}
	return s.commands.PreviewRecordBatchLifecycle(ctx, actor, projectID, input)
}

// ApplyRecordBatchLifecycle applies a previewed batch lifecycle change.
func (s *Service) ApplyRecordBatchLifecycle(ctx context.Context, actor Actor, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecycleResult, error) {
	if actor.IsApplication() {
		return RecordBatchLifecycleResult{}, applicationOperationForbidden()
	}
	if s.commands.ApplyRecordBatchLifecycle == nil {
		return RecordBatchLifecycleResult{}, errRecordCommandEngineMissing
	}
	return s.commands.ApplyRecordBatchLifecycle(ctx, actor, projectID, input)
}

// PreviewRecordNodeIntentBatch dry-runs a batch node confirm or return.
func (s *Service) PreviewRecordNodeIntentBatch(ctx context.Context, actor Actor, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	if s.commands.PreviewRecordNodeIntentBatch == nil {
		return RecordBatchUpdatePreview{}, errRecordCommandEngineMissing
	}
	return s.commands.PreviewRecordNodeIntentBatch(ctx, actor, projectID, input)
}

// EnqueueRecordNodeIntentBatch queues a previewed batch node intent.
func (s *Service) EnqueueRecordNodeIntentBatch(ctx context.Context, actor Actor, projectID string, input RecordBatchNodeActionInput) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if s.commands.EnqueueRecordNodeIntentBatch == nil {
		return RecordNodeIntentReceipt{}, errRecordCommandEngineMissing
	}
	return s.commands.EnqueueRecordNodeIntentBatch(ctx, actor, projectID, input)
}

// RecordNodeSubmissionFlow returns the node-flow projection for one work item.
func (s *Service) RecordNodeSubmissionFlow(ctx context.Context, actor Actor, projectID, recordID string) (RecordNodeFlow, error) {
	if actor.IsApplication() {
		return RecordNodeFlow{}, applicationOperationForbidden()
	}
	if s.commands.RecordNodeSubmissionFlow == nil {
		return RecordNodeFlow{}, errRecordCommandEngineMissing
	}
	return s.commands.RecordNodeSubmissionFlow(ctx, actor, projectID, recordID)
}

// EnqueueRecordNodeIntent queues one member node action.
func (s *Service) EnqueueRecordNodeIntent(ctx context.Context, actor Actor, projectID, recordID, nodeID, idempotencyKey string, input RecordNodeActionInput) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if s.commands.EnqueueRecordNodeIntent == nil {
		return RecordNodeIntentReceipt{}, errRecordCommandEngineMissing
	}
	return s.commands.EnqueueRecordNodeIntent(ctx, actor, projectID, recordID, nodeID, idempotencyKey, input)
}

// EnqueueRecordNodeNotificationIntent queues one member node action proven by
// a notification action token.
func (s *Service) EnqueueRecordNodeNotificationIntent(ctx context.Context, actor Actor, projectID, recordID, nodeID, idempotencyKey, notificationToken string, input RecordNodeActionInput) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if s.commands.EnqueueRecordNodeNotificationIntent == nil {
		return RecordNodeIntentReceipt{}, errRecordCommandEngineMissing
	}
	return s.commands.EnqueueRecordNodeNotificationIntent(ctx, actor, projectID, recordID, nodeID, idempotencyKey, notificationToken, input)
}

// SetRecordNodeAssignees replaces one node's assignees or linked role members.
func (s *Service) SetRecordNodeAssignees(ctx context.Context, actor Actor, projectID, recordID, nodeID string, input SetRecordNodeAssigneesInput) (RecordNodeFlow, error) {
	if actor.IsApplication() {
		return RecordNodeFlow{}, applicationOperationForbidden()
	}
	if s.commands.SetRecordNodeAssignees == nil {
		return RecordNodeFlow{}, errRecordCommandEngineMissing
	}
	return s.commands.SetRecordNodeAssignees(ctx, actor, projectID, recordID, nodeID, input)
}

// PreviewRecordWorkflowMigration dry-runs moving records onto another workflow.
func (s *Service) PreviewRecordWorkflowMigration(ctx context.Context, actor Actor, projectID string, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, error) {
	if actor.IsApplication() {
		return RecordWorkflowMigrationPreview{}, applicationOperationForbidden()
	}
	if s.commands.PreviewRecordWorkflowMigration == nil {
		return RecordWorkflowMigrationPreview{}, errRecordCommandEngineMissing
	}
	return s.commands.PreviewRecordWorkflowMigration(ctx, actor, projectID, input)
}

// ApplyRecordWorkflowMigration applies a previewed workflow migration.
func (s *Service) ApplyRecordWorkflowMigration(ctx context.Context, actor Actor, projectID string, input RecordWorkflowMigrationInput, previewHash string) (RecordWorkflowMigrationResult, error) {
	if actor.IsApplication() {
		return RecordWorkflowMigrationResult{}, applicationOperationForbidden()
	}
	if s.commands.ApplyRecordWorkflowMigration == nil {
		return RecordWorkflowMigrationResult{}, errRecordCommandEngineMissing
	}
	return s.commands.ApplyRecordWorkflowMigration(ctx, actor, projectID, input, previewHash)
}
