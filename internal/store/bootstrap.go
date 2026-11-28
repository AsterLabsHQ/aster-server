package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// LocalBootstrapPrincipal is the operator-selected identity for loopback demo mode.
func LocalBootstrapPrincipal(ctx context.Context, db *sql.DB) (Principal, error) {
	var actor Principal
	err := db.QueryRowContext(ctx, `SELECT tenant_id, member_id FROM local_bootstrap_identity WHERE singleton`).
		Scan(&actor.TenantID, &actor.MemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, errors.New("local workspace is not initialized; run bootstrap-local")
	}
	if err != nil {
		return Principal{}, fmt.Errorf("load local workspace identity: %w", err)
	}
	return actor, nil
}

func BootstrapLocal(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE local_bootstrap_identity IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	var tenantID, memberID string
	var userID uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT fixture.tenant_id, fixture.member_id, member.user_id
		FROM local_bootstrap_identity fixture JOIN tenant_members member
		ON (member.tenant_id, member.id) = (fixture.tenant_id, fixture.member_id) WHERE fixture.singleton`).
		Scan(&tenantID, &memberID, &userID)
	if err == nil {
		if err := ensureFixtureTenantAdmin(ctx, tx, tenantID, memberID, userID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := createLocalBootstrapIdentity(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func createLocalBootstrapIdentity(ctx context.Context, tx *sql.Tx) error {
	tenantID, err := newSystemID()
	if err != nil {
		return err
	}
	memberID, err := newSystemID()
	if err != nil {
		return err
	}
	userID, err := newSystemUUID()
	if err != nil {
		return err
	}
	client := entInTransaction(tx)
	if err := client.Tenant.Create().SetID(tenantID).SetName("本地工作区").SetSlug("ones-local").Exec(ctx); err != nil {
		return err
	}
	if err := client.User.Create().SetID(userID).SetDisplayName("本地管理员").Exec(ctx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id) VALUES ($1, $2, $3)`,
		tenantID, memberID, userID); err != nil {
		return err
	}
	if err := ensureFixtureTenantAdmin(ctx, tx, tenantID, memberID, userID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO local_bootstrap_identity (tenant_id, member_id) VALUES ($1, $2)`, tenantID, memberID)
	return err
}
