package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	tenantManagePermission            = "tenant.manage"
	memberAccessTokenManagePermission = "member_access_token.manage"
)

func tenantAdminRequired() error {
	return errs.Forbidden(errs.CodeTenantAdminRequired, "需要租户管理员权限")
}

func tenantMembershipRequired() error {
	return errs.Forbidden("tenant_membership_required", "需要组织成员权限")
}

func applicationOperationForbidden() error {
	return errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL, subject.TenantID(), subject.MemberID()).Scan(&active)
	if err == nil && !active {
		return tenantMembershipRequired()
	}
	return err
}

func requireTenantAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member {
		return tenantAdminRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		subject.TenantID(), subject.MemberID()).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

// RequireTenantAdminTx authorizes a direct tenant administrator. Write callers
// also bind membership, account status, and the grant against revocation.
func RequireTenantAdminTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, lock bool) error {
	if !lock {
		return requireTenantAdmin(ctx, tx, subject)
	}
	if subject.Kind() != authz.Member {
		return tenantAdminRequired()
	}
	if err := lockTenantDirectory(ctx, tx, subject.TenantID(), false); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT account.id FROM tenant_members member
		JOIN users account ON account.id=member.user_id
		WHERE (member.tenant_id,member.id)=($1,$2) FOR SHARE OF account`, subject.TenantID(), subject.MemberID()); err != nil {
		return err
	}
	var memberID string
	err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
		WHERE (tenant_id,member_id)=($1,$2) FOR SHARE`, subject.TenantID(), subject.MemberID()).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return tenantAdminRequired()
	}
	if err != nil {
		return err
	}
	return requireTenantAdmin(ctx, tx, subject)
}

func requireTenantManagement(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if err := requireTenantAdmin(ctx, tx, subject); err != nil {
		return err
	}
	_, err := authz.NewTenantContext(tx, subject, subject.TenantID(), tenantManagePermission)
	return err
}

// Tenant-only mutations have no project lock to serialize against member deactivation.
func requireTenantManagementWrite(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member {
		return tenantAdminRequired()
	}
	if err := lockTenantDirectory(ctx, tx, subject.TenantID(), false); err != nil {
		return err
	}
	return requireTenantManagement(ctx, tx, subject)
}

// Directory writes conflict with the shared lock taken by credential and ACL operations.
func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	var id string
	var err error
	if exclusive {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

const tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`
