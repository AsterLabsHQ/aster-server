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

// WithRecordCommandEngine connects the remaining Phase-2 record command surface
// (node submission flow, single/notification node intent, node assignees, and
// workflow migration) to the legacy Store engine until Phase 2 migrates them.
func WithRecordCommandEngine(engine workitemkit.RecordCommandEngine) Option {
	return func(s *Service) { s.commands = engine }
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
