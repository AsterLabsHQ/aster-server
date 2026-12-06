package store

import (
	"context"
	"database/sql"
	"errors"
)

// Creation and ACL membership edits take the shared lock before locking a project or space.
func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	query := `SELECT id FROM tenants WHERE id = $1 FOR SHARE`
	if exclusive {
		query = `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`
	}
	var id string
	err := tx.QueryRowContext(ctx, query, tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func (s *Store) ActiveTenantMember(ctx context.Context, actor Principal) (bool, error) {
	if actor.IsApplication() {
		return false, nil
	}
	return tenantMemberActive(ctx, s.db, actor.TenantID, actor.MemberID)
}

type tenantMemberLookup interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

func tenantMemberActive(ctx context.Context, db tenantMemberLookup, tenantID, memberID string) (bool, error) {
	var active bool
	err := db.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL, tenantID, memberID).Scan(&active)
	return active, err
}
