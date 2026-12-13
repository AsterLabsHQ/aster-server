package review

import (
	"context"
	"database/sql"

	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
)

// Writer exposes transaction-bound writes and gate queries owned by the review domain.
type Writer struct {
	MoveReviewIssueGates func(ctx context.Context, tx *sql.Tx, input reviewmodel.MoveReviewIssueGatesInput) error
	HasOpenReviewIssues  func(ctx context.Context, tx *sql.Tx, tenantID, projectID, sourceRecordID, nodeID string, attempt int) (bool, error)
	ClosedIssueSources   func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, issueIDs []string) ([]string, error)
	LoadClosedReviewGate func(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (reviewmodel.ClosedReviewGate, error)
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
