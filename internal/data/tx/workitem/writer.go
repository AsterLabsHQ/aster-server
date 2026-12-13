package workitem

import (
	"context"
	"database/sql"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// AttachmentClaimWriter replaces record_file_bindings in the record's write transaction.
type AttachmentClaimWriter interface {
	ClaimRecordAttachments(ctx context.Context, tx *sql.Tx, input workitemmodel.AttachmentClaimInput) error
}

// RoleDefaultBindingsWriter executes transaction-bound checks, pruning, and
// member cleanup on project_role_default_binding_members and
// project_role_default_binding_revisions inside the caller's *sql.Tx.
type RoleDefaultBindingsWriter interface {
	CheckAdoption(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
	PruneBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
	ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error
}

// LinkWriter executes transaction-bound record_links mutations and hierarchy
// cycle/depth/cardinality validation owned by the workitem domain inside the
// caller's *sql.Tx.
type LinkWriter interface {
	InsertLink(ctx context.Context, tx *sql.Tx, input workitemmodel.InsertLinkInput) (bool, error)
	DeleteLink(ctx context.Context, tx *sql.Tx, tenantID, projectID string, link workitemmodel.Link) error
}

// Writer bundles transaction-bound write contracts owned by the workitem
// domain and used by collaborators within their transaction.
type Writer struct {
	AttachmentClaims         AttachmentClaimWriter
	RoleDefaultBindings      RoleDefaultBindingsWriter
	Links                    LinkWriter
	RecordCommands           RecordCommandWriter
	RecordLifecycle          RecordLifecycleWriter
	RecordNumbering          RecordNumberingWriter
	IdempotencyReceipts      IdempotencyReceiptWriter
	RecordAssignments        RecordAssignmentWriter
	RecordNodes              RecordNodeWriter
	RecordNodeReads          RecordNodeReader
	RecordNodeIntents        RecordNodeIntentWriter
	RecordWorkflowMigrations RecordWorkflowMigrationWriter
	RecordPipeline           RecordPipeline
}

func (writer Writer) empty() bool {
	return writer.AttachmentClaims == nil && writer.RoleDefaultBindings == nil && writer.Links == nil &&
		writer.RecordCommands == nil && writer.RecordLifecycle == nil && writer.RecordNumbering == nil &&
		writer.IdempotencyReceipts == nil && writer.RecordAssignments == nil && writer.RecordNodes == nil &&
		writer.RecordNodeReads == nil && writer.RecordNodeIntents == nil && writer.RecordWorkflowMigrations == nil &&
		writer.RecordPipeline == nil
}

type writerKey struct{}

// WithWriter attaches writer to ctx for transaction-bound workitem writes.
func WithWriter(ctx context.Context, writer Writer) context.Context {
	if writer.empty() {
		return ctx
	}
	return context.WithValue(ctx, writerKey{}, writer)
}

// WriterFrom returns the workitem writer attached to ctx, if any.
func WriterFrom(ctx context.Context) Writer {
	writer, _ := ctx.Value(writerKey{}).(Writer)
	return writer
}
