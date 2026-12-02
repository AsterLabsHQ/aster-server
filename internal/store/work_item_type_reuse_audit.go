package store

import (
	"context"
	"database/sql"
	"errors"
)

type workItemTypeReuseAuditKey struct{}

// workItemTypeReuseAudit is provenance for project events emitted by the reuse
// worker. The worker still executes with the recorded creator's member access.
type workItemTypeReuseAudit struct {
	tx                                *sql.Tx
	tenantID, projectID, memberID, id string
}

func withWorkItemTypeReuseAudit(ctx context.Context, tx *sql.Tx, actor Principal, projectID, id string) context.Context {
	return context.WithValue(ctx, workItemTypeReuseAuditKey{}, workItemTypeReuseAudit{
		tx: tx, tenantID: actor.TenantID, projectID: projectID, memberID: actor.MemberID, id: id,
	})
}

func projectEventAttribution(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, requestID string,
) (eventActor, string, error) {
	actor := principalEventActor(principal)
	audit, exists := ctx.Value(workItemTypeReuseAuditKey{}).(workItemTypeReuseAudit)
	if !exists {
		return actor, requestID, nil
	}
	if tx == nil || audit.tx != tx || audit.tenantID == "" || audit.tenantID != principal.TenantID ||
		audit.projectID == "" || audit.projectID != projectID || audit.memberID == "" || audit.memberID != actor.MemberID ||
		actor.Kind != "member" || !validSystemID(audit.id) || !audit.permits(eventType, resource) {
		return eventActor{}, "", errors.New("work item type reuse audit outside worker scope")
	}
	return eventActor{Kind: "system", WorkItemTypeReuseID: audit.id}, "work-item-type-reuse:" + audit.id, nil
}

func (audit workItemTypeReuseAudit) permits(eventType string, resource eventResource) bool {
	switch eventType {
	case "project.config_published":
		return resource.Type == "project_config" && resource.ID == audit.projectID
	case "project.cross_space_field_bindings_updated":
		return resource.Type == "project_cross_space_field_bindings" && resource.ID == audit.projectID
	case "project.type_reuse_synced", "project.type_reuse_blocked":
		return resource.Type == "work_item_type_reuse" && resource.ID == audit.id
	default:
		return false
	}
}
