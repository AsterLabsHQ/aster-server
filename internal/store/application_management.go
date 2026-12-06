package store

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

const (
	ApplicationScopeProjectsRead   = "projects:read"
	ApplicationScopeWorkItemsRead  = "work_items:read"
	ApplicationScopeWorkItemsWrite = "work_items:write"
	ApplicationScopeEventsRead     = "events:read"
)

func ensureFixtureTenantAdmin(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id)
		SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3
		AND disabled_at IS NULL ON CONFLICT DO NOTHING`,
		tenantID, memberID, userID)
	return err
}
