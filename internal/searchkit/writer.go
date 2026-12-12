// Package searchkit defines the L2 zero-SQL transaction contract for
// search_documents mutations owned by the search domain.
package searchkit

import (
	"context"
	"database/sql"
	"encoding/json"
)

// RecordTextInput carries the source work-item fields indexed in the caller's
// transaction.
type RecordTextInput struct {
	ID     string
	TypeID string
	Title  string
	Values map[string]json.RawMessage
}

// RecordCommentInput carries a work-item comment body to index or clear in the
// caller's transaction. An empty Body removes the indexed comment fragment.
type RecordCommentInput struct {
	RecordID  string
	CommentID string
	Body      string
}

// Writer executes transaction-bound search_documents writes owned by the search
// domain inside the caller's *sql.Tx.
type Writer interface {
	WriteCatalogTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, id, title string) error
	SyncRecordText(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record RecordTextInput, titleChanged bool, fieldIDs []string) error
	SyncRecordVersion(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, versionID string) error
	SyncRecordComment(ctx context.Context, tx *sql.Tx, tenantID, projectID string, comment RecordCommentInput) error
	RemoveRecordDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error
	SyncRecordDocumentsBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error
	SeedDemoRecordDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error
	SeedDemoCatalogDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error
}

type writerKey struct{}

// WithWriter attaches writer to ctx for transaction-bound search document writes.
func WithWriter(ctx context.Context, writer Writer) context.Context {
	if writer == nil {
		return ctx
	}
	return context.WithValue(ctx, writerKey{}, writer)
}

// WriterFrom returns the search document writer bound to ctx, or nil if unset.
func WriterFrom(ctx context.Context) Writer {
	writer, _ := ctx.Value(writerKey{}).(Writer)
	return writer
}
