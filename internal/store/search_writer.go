package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/searchkit"
)

// WithSearchWriter injects transaction-bound search_documents commands owned by
// the search domain into legacy Store write transactions.
func WithSearchWriter(writer searchkit.Writer) StoreOption {
	return func(s *Store) { s.searchWriter = writer }
}

func (s *Store) withSearchWriter(ctx context.Context) context.Context {
	if s == nil || s.searchWriter == nil {
		return ctx
	}
	return searchkit.WithWriter(ctx, s.searchWriter)
}

func writeCatalogSearchTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, id, title string) error {
	writer := searchkit.WriterFrom(ctx)
	if writer == nil {
		return nil
	}
	return writer.WriteCatalogTitle(ctx, tx, tenantID, projectID, kind, id, title)
}

func syncRecordSearchText(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record,
	titleChanged bool, fieldIDs []string,
) error {
	writer := searchkit.WriterFrom(ctx)
	if writer == nil {
		return nil
	}
	return writer.SyncRecordText(ctx, tx, tenantID, projectID, searchkit.RecordTextInput{
		ID:     record.ID,
		TypeID: record.TypeID,
		Title:  record.Title,
		Values: record.Values,
	}, titleChanged, fieldIDs)
}

func syncRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID string, comment RecordComment) error {
	writer := searchkit.WriterFrom(ctx)
	if writer == nil {
		return nil
	}
	return writer.SyncRecordComment(ctx, tx, tenantID, projectID, searchkit.RecordCommentInput{
		RecordID:  comment.RecordID,
		CommentID: comment.ID,
		Body:      comment.Body,
	})
}

func removeRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, commentID string) error {
	writer := searchkit.WriterFrom(ctx)
	if writer == nil {
		return nil
	}
	return writer.SyncRecordComment(ctx, tx, tenantID, projectID, searchkit.RecordCommentInput{
		RecordID:  recordID,
		CommentID: commentID,
		Body:      "",
	})
}

func removeRecordSearchDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	writer := searchkit.WriterFrom(ctx)
	if writer == nil {
		return nil
	}
	return writer.RemoveRecordDocuments(ctx, tx, tenantID, projectID, recordIDs)
}

func syncRecordSearchDocumentsBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	writer := searchkit.WriterFrom(ctx)
	if writer == nil {
		return nil
	}
	return writer.SyncRecordDocumentsBatch(ctx, tx, tenantID, projectID, recordIDs)
}
