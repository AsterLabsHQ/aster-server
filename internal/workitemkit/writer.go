package workitemkit

import (
	"context"
	"database/sql"
)

// AttachmentClaimInput identifies the staged attachment IDs to bind to one
// work-item attachment field inside the caller's write transaction.
type AttachmentClaimInput struct {
	TenantID       string
	ProjectID      string
	RecordID       string
	FieldID        string
	AttachmentIDs  []string
	MemberID       string
	InstallationID string
}

// AttachmentClaimWriter executes transaction-bound project_attachments claim
// mutations owned by the workitem domain inside the caller's *sql.Tx.
type AttachmentClaimWriter interface {
	ClaimRecordAttachments(ctx context.Context, tx *sql.Tx, input AttachmentClaimInput) error
}

// RoleDefaultBindingsWriter executes transaction-bound checks, pruning, and
// member cleanup on project_role_default_binding_members and
// project_role_default_binding_revisions inside the caller's *sql.Tx.
type RoleDefaultBindingsWriter interface {
	CheckAdoption(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
	PruneBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
	ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error
}

// Writer bundles transaction-bound write contracts owned by the workitem
// domain and injected into legacy Store or cross-domain collaborators.
type Writer struct {
	AttachmentClaims    AttachmentClaimWriter
	RoleDefaultBindings RoleDefaultBindingsWriter
}

type writerKey struct{}

// WithWriter attaches writer to ctx for transaction-bound workitem writes.
func WithWriter(ctx context.Context, writer Writer) context.Context {
	if writer.AttachmentClaims == nil && writer.RoleDefaultBindings == nil {
		return ctx
	}
	return context.WithValue(ctx, writerKey{}, writer)
}

// WriterFrom returns the workitem writer attached to ctx, if any.
func WriterFrom(ctx context.Context) Writer {
	writer, _ := ctx.Value(writerKey{}).(Writer)
	return writer
}
