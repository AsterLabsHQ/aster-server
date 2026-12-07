package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/workitemkit"
)

var (
	errMissingWorkItemAttachmentClaimWriter = errors.New("workitem attachment claim writer is required")
	defaultTestWorkItemWriter               workitemkit.Writer
)

// WithWorkItemWriter injects transaction-bound workitem write contracts owned
// by the workitem domain into legacy Store write transactions.
func WithWorkItemWriter(writer workitemkit.Writer) StoreOption {
	return func(s *Store) { s.workItemWriter = writer }
}

func (s *Store) withWorkItemWriter(ctx context.Context) context.Context {
	writer := s.workItemWriter
	if writer.AttachmentClaims == nil {
		writer.AttachmentClaims = defaultTestWorkItemWriter.AttachmentClaims
	}
	if writer.RoleDefaultBindings == nil {
		writer.RoleDefaultBindings = defaultTestWorkItemWriter.RoleDefaultBindings
	}
	return workitemkit.WithWriter(ctx, writer)
}

func attachmentClaimWriterFrom(ctx context.Context) (workitemkit.AttachmentClaimWriter, error) {
	writer := workitemkit.WriterFrom(ctx).AttachmentClaims
	if writer == nil {
		writer = defaultTestWorkItemWriter.AttachmentClaims
	}
	if writer == nil {
		return nil, errMissingWorkItemAttachmentClaimWriter
	}
	return writer, nil
}

// AppendWorkItemProjectEventTx appends a project-scoped audit and outbox event
// (plus follower / mention notification fan-out) inside the caller's write
// transaction until eventkit owns project events.
func AppendWorkItemProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return appendEvent(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data)
}
