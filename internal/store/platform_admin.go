package store

import (
	"context"
	"database/sql"
	"errors"
)

// GrantPlatformAdmin is a trusted operator command; it is not reachable via the application API.
func (s *Store) GrantPlatformAdmin(ctx context.Context, tenantID, memberID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		return err
	}
	var userID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT m.user_id::text
		FROM tenant_members m
		LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active')`,
		tenantID, memberID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_member_not_found", "租户成员不存在")
	}
	if err != nil {
		return err
	}
	if !userID.Valid || userID.String == "" {
		return conflict("member_user_required", "该成员未绑定活跃用户账号，无法授予平台管理员权限")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO platform_admins (user_id) VALUES ($1::uuid) ON CONFLICT DO NOTHING`, userID.String); err != nil {
		return err
	}
	return tx.Commit()
}
