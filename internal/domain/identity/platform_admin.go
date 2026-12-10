package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"ones.local/backend/internal/platform/errs"
)

// GrantPlatformAdmin is a trusted operator command.
func (s *Service) GrantPlatformAdmin(ctx context.Context, tenantID, memberID string) error {
	return s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
			return err
		}
		var userID uuid.NullUUID
		err := tx.QueryRowContext(ctx, `SELECT m.user_id
			FROM tenant_members m
			WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL
			FOR NO KEY UPDATE OF m`,
			tenantID, memberID).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return errs.Concealed("tenant_member_not_found", "租户成员不存在")
		}
		if err != nil {
			return err
		}
		if !userID.Valid {
			return errs.Conflict("member_user_required", "该成员未绑定活跃用户账号，无法授予平台管理员权限")
		}
		active, err := lockUserAccount(ctx, tx, userID.UUID)
		if err != nil {
			return err
		}
		if !active {
			return errs.Concealed("tenant_member_not_found", "租户成员不存在")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_admins (user_id) VALUES ($1) ON CONFLICT DO NOTHING`, userID.UUID); err != nil {
			return err
		}
		// Revoke outstanding password setup links once an account becomes a platform administrator.
		_, err = tx.ExecContext(ctx, `UPDATE user_password_setups SET revoked_at = clock_timestamp()
			WHERE user_id = $1 AND consumed_at IS NULL AND revoked_at IS NULL`, userID.UUID)
		return err
	})
}
