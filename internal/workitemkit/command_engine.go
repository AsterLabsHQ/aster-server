package workitemkit

import (
	"context"
	"database/sql"
)

// RecordCommandEngine connects the workitem command surface to the
// definition-driven record pipeline (field and flow validation, node runtime,
// task templates, cross-space fan-out, automation causation, and planning
// hooks) that still shares unextracted planning state. Each hook runs its own
// write transaction with the established lock order (tenant directory →
// project FOR UPDATE → number series → records ORDER BY id COLLATE "C") and
// writes workitem-owned tables only through the domain writers in Writer.
type RecordCommandEngine struct {
	CreateWorkItem              func(ctx context.Context, actor Actor, projectID string, input CreateWorkItemInput, idempotencyKey string) (Record, error)
	UpdateWorkItem              func(ctx context.Context, actor Actor, projectID, recordID string, input UpdateWorkItemInput) (Record, error)
	SetRecordArchived           func(ctx context.Context, actor Actor, projectID, recordID string, revision WorkItemRevision, archived bool) (Record, error)
	DeleteRecord                func(ctx context.Context, actor Actor, projectID, recordID string, revision WorkItemRevision) error
	RecordRecycleBin            func(ctx context.Context, actor Actor, projectID string, input RecordPageQuery) (RecordRecycleBinPage, error)
	RestoreRecordFromRecycleBin func(ctx context.Context, actor Actor, projectID, recordID string, revision WorkItemRevision) (RecordRecycleBinEntry, error)

	PreviewRecordBatchUpdate     func(ctx context.Context, actor Actor, projectID string, input RecordBatchUpdateInput) (RecordBatchUpdatePreview, error)
	ApplyRecordBatchUpdate       func(ctx context.Context, actor Actor, projectID string, input RecordBatchUpdateInput) (WorkItemBatchResult, error)
	PreviewRecordBatchTransition func(ctx context.Context, actor Actor, projectID string, input RecordBatchTransitionInput) (RecordBatchUpdatePreview, error)
	ApplyRecordBatchTransition   func(ctx context.Context, actor Actor, projectID string, input RecordBatchTransitionInput) (WorkItemBatchResult, error)
	PreviewRecordBatchLifecycle  func(ctx context.Context, actor Actor, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecyclePreview, error)
	ApplyRecordBatchLifecycle    func(ctx context.Context, actor Actor, projectID string, input RecordBatchLifecycleInput) (RecordBatchLifecycleResult, error)
	PreviewRecordNodeIntentBatch func(ctx context.Context, actor Actor, projectID string, input RecordBatchNodeActionInput) (RecordBatchUpdatePreview, error)
	EnqueueRecordNodeIntentBatch func(ctx context.Context, actor Actor, projectID string, input RecordBatchNodeActionInput) (RecordNodeIntentReceipt, error)

	RecordNodeSubmissionFlow            func(ctx context.Context, actor Actor, projectID, recordID string) (RecordNodeFlow, error)
	EnqueueRecordNodeIntent             func(ctx context.Context, actor Actor, projectID, recordID, nodeID, idempotencyKey string, input RecordNodeActionInput) (RecordNodeIntentReceipt, error)
	EnqueueRecordNodeNotificationIntent func(ctx context.Context, actor Actor, projectID, recordID, nodeID, idempotencyKey, notificationToken string, input RecordNodeActionInput) (RecordNodeIntentReceipt, error)
	SetRecordNodeAssignees              func(ctx context.Context, actor Actor, projectID, recordID, nodeID string, input SetRecordNodeAssigneesInput) (RecordNodeFlow, error)

	PreviewRecordWorkflowMigration func(ctx context.Context, actor Actor, projectID string, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, error)
	ApplyRecordWorkflowMigration   func(ctx context.Context, actor Actor, projectID string, input RecordWorkflowMigrationInput, previewHash string) (RecordWorkflowMigrationResult, error)

	// AuthorizeNodeIntentWithdrawal checks, inside the domain's withdrawal
	// transaction, that actor may withdraw its own pending node intents in
	// projectID: application rejection, tenant directory lock, current member
	// node-action authority, and its durable admission fence.
	AuthorizeNodeIntentWithdrawal func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) error
	// ClaimNodeIntentAuthority re-reads, under the worker's tenant and project
	// locks, the current same-transaction authority of the member who queued
	// claim. A 4xx domain error means the authority was revoked.
	ClaimNodeIntentAuthority func(ctx context.Context, tx *sql.Tx, claim NodeIntentClaim) (NodeIntentAuthority, error)
}

// NodeIntentClaim identifies one due member node intent selected by the worker.
type NodeIntentClaim struct {
	TenantID  string
	ProjectID string
	ID        string
	MemberID  string
}

// NodeIntentJob is the claimed record_node_intents row the worker executes.
type NodeIntentJob struct {
	NodeIntentClaim
	Operation       string
	ProjectRevision int64
	MemberFence     []byte
	ItemCount       int
	Failures        int
	Expired         bool
}

// NodeIntentAuthority is the member authority loaded inside the worker's
// claiming transaction.
type NodeIntentAuthority struct {
	// ProjectRevision is the current project configuration revision.
	ProjectRevision int64
	// MemberFence is the member's current durable admission fence.
	MemberFence [32]byte
	// Execute previews every item on the initial project state and then
	// replays the native node mutations under the same project lock.
	Execute func(ctx context.Context, job NodeIntentJob) error
}
