package workitemkit

import (
	"context"
	"database/sql"
)

// RecordCommandEngine holds ONLY the remaining Phase-2 node-flow and workflow
// migration command callbacks until Batch 8B Phase 2 migrates them into
// internal/domain/workitem and removes this type completely.
type RecordCommandEngine struct {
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
