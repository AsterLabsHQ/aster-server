package identityfixture

import (
	"context"
	"database/sql"
	"errors"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// BootstrapTenantAdmin seeds authorization in an isolated test database.
func BootstrapTenantAdmin(ctx context.Context, conn *sql.DB, tenantID, memberID string) error {
	return platformdb.NewTxManager(conn).ReadWrite(ctx, func(tx *sql.Tx) error {
		var tenant string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR NO KEY UPDATE`, tenantID).Scan(&tenant); err != nil {
			return err
		}
		var exists bool
		err := tx.QueryRowContext(ctx, `WITH member AS (
			SELECT m.tenant_id,m.id,m.kind,u.status FROM tenant_members m LEFT JOIN users u ON u.id=m.user_id
			WHERE (m.tenant_id,m.id)=($1,$2) AND m.disabled_at IS NULL AND m.left_at IS NULL
		), added AS (
			INSERT INTO tenant_admins (tenant_id,member_id,role)
			SELECT tenant_id,id,CASE WHEN kind='human' AND status='active' AND NOT EXISTS (
				SELECT 1 FROM tenant_admins a WHERE a.tenant_id=$1 AND a.role='owner'
			) THEN 'owner' ELSE 'admin' END
			FROM member ON CONFLICT DO NOTHING
		) SELECT EXISTS (SELECT 1 FROM member)`, tenantID, memberID).Scan(&exists)
		if err == nil && !exists {
			return errors.New("identity fixture: tenant member is unavailable")
		}
		return err
	})
}
