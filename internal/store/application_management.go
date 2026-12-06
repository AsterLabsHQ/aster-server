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

// GrantTenantAdmin is a trusted operator command; it is not reachable via the application API.
func (s *Store) GrantTenantAdmin(ctx context.Context, tenantID, memberID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		return err
	}
	var exists bool
	err = tx.QueryRowContext(ctx, `WITH member AS (
		SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND disabled_at IS NULL
	), added AS (
		INSERT INTO tenant_admins (tenant_id, member_id) SELECT tenant_id, id FROM member ON CONFLICT DO NOTHING
	) SELECT EXISTS (SELECT 1 FROM member)`, tenantID, memberID).Scan(&exists)
	if err == nil && !exists {
		return missing("tenant_member_not_found", "租户成员不存在")
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func ensureFixtureTenantAdmin(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id)
		SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3
		AND disabled_at IS NULL ON CONFLICT DO NOTHING`,
		tenantID, memberID, userID)
	return err
}
