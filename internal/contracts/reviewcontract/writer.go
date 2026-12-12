package reviewcontract

import (
	"context"
	"database/sql"
)

// ReviewIssueGateMove describes how an open review issue gate remaps during workflow migration.
type ReviewIssueGateMove struct {
	SourceNodeID string `json:"source_node_id"`
	TargetNodeID string `json:"target_node_id"`
	FromAttempt  int    `json:"from_attempt"`
}

// MoveReviewIssueGatesInput updates gate coordinates after inserting a workflow migration receipt.
type MoveReviewIssueGatesInput struct {
	TenantID         string
	ProjectID        string
	SourceRecordID   string
	NewWorkflowEpoch int64
	Moves            []ReviewIssueGateMove
}

// ClosedReviewGate identifies an active review node unblocked by a closed review issue.
type ClosedReviewGate struct {
	Present    bool
	RecordID   string
	WorkflowID string
	NodeID     string
	Attempt    int
}

// Writer exposes transaction-bound writes and gate queries owned by the review domain.
type Writer struct {
	MoveReviewIssueGates func(ctx context.Context, tx *sql.Tx, input MoveReviewIssueGatesInput) error
	HasOpenReviewIssues  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, sourceRecordID, nodeID string, attempt int) (bool, error)
	ClosedIssueSources   func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, issueIDs []string) ([]string, error)
	LoadClosedReviewGate func(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (ClosedReviewGate, error)
}

type writerKey struct{}

// WithWriter attaches the review domain's transactional writer and gate queries to ctx.
func WithWriter(ctx context.Context, writer Writer) context.Context {
	return context.WithValue(ctx, writerKey{}, writer)
}

// WriterFrom returns the review domain writer attached to ctx, if any.
func WriterFrom(ctx context.Context) Writer {
	writer, _ := ctx.Value(writerKey{}).(Writer)
	return writer
}
