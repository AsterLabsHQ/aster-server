package search

import (
	"context"
	"database/sql"

	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
)

// Writer executes transaction-bound search_documents writes owned by the search
// domain inside the caller's *sql.Tx.
type Writer interface {
	WriteCatalogTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, id, title string) error
	SyncRecordText(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record searchmodel.RecordTextInput, titleChanged bool, fieldIDs []string) error
	SyncRecordComment(ctx context.Context, tx *sql.Tx, tenantID, projectID string, comment searchmodel.RecordCommentInput) error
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
