package definitioncontract

import (
	"context"
	"database/sql"
)

type workItemTypeReuseAuditKey struct{}

// WorkItemTypeReuseAudit carries transaction-bound provenance for project
// events emitted by the work-item type reuse background worker.
type WorkItemTypeReuseAudit struct {
	Tx        *sql.Tx
	TenantID  string
	ProjectID string
	MemberID  string
	ID        string
}

// WithWorkItemTypeReuseAudit binds reuse worker audit provenance to ctx for tx.
func WithWorkItemTypeReuseAudit(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID, id string) context.Context {
	return context.WithValue(ctx, workItemTypeReuseAuditKey{}, WorkItemTypeReuseAudit{
		Tx:        tx,
		TenantID:  tenantID,
		ProjectID: projectID,
		MemberID:  memberID,
		ID:        id,
	})
}

// WorkItemTypeReuseAuditFrom returns the reuse worker audit provenance bound to ctx.
func WorkItemTypeReuseAuditFrom(ctx context.Context) (WorkItemTypeReuseAudit, bool) {
	audit, ok := ctx.Value(workItemTypeReuseAuditKey{}).(WorkItemTypeReuseAudit)
	return audit, ok
}

// Permits reports whether the given project event and resource may be
// attributed to this work-item type reuse run.
func (audit WorkItemTypeReuseAudit) Permits(eventType, resourceType, resourceID string) bool {
	switch eventType {
	case "project.config_published":
		return resourceType == "project_config" && resourceID == audit.ProjectID
	case "project.cross_space_field_bindings_updated":
		return resourceType == "project_cross_space_field_bindings" && resourceID == audit.ProjectID
	case "project.type_reuse_synced", "project.type_reuse_blocked":
		return resourceType == "work_item_type_reuse" && resourceID == audit.ID
	default:
		return false
	}
}
