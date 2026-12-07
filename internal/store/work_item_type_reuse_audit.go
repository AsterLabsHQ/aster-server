package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/definitionkit"
)

func withWorkItemTypeReuseAudit(ctx context.Context, tx *sql.Tx, actor Principal, projectID, id string) context.Context {
	return definitionkit.WithWorkItemTypeReuseAudit(ctx, tx, actor.TenantID, projectID, actor.MemberID, id)
}

func projectEventAttribution(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, requestID string,
) (eventActor, string, error) {
	actor := principalEventActor(principal)
	audit, exists := definitionkit.WorkItemTypeReuseAuditFrom(ctx)
	if !exists {
		return actor, requestID, nil
	}
	if tx == nil || audit.Tx != tx || audit.TenantID == "" || audit.TenantID != principal.TenantID ||
		audit.ProjectID == "" || audit.ProjectID != projectID || audit.MemberID == "" || audit.MemberID != actor.MemberID ||
		actor.Kind != "member" || !validSystemID(audit.ID) || !audit.Permits(eventType, resource.Type, resource.ID) {
		return eventActor{}, "", errors.New("work item type reuse audit outside worker scope")
	}
	return eventActor{Kind: "system", WorkItemTypeReuseID: audit.ID}, "work-item-type-reuse:" + audit.ID, nil
}
