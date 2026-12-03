package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authz"
)

const (
	tenantManagePermission                  = "tenant.manage"
	applicationManagePermission             = "application.manage"
	applicationProjectGrantManagePermission = "application_project_grant.manage"
	memberAccessTokenManagePermission       = "member_access_token.manage"
	platformManagePermission                = "platform.manage"
)

func tenantAdminRequired() error {
	return &Error{Code: "tenant_admin_required", Message: "需要租户管理员权限", Status: 403}
}

// requireTenantAdmin checks the tenant role independently of any project,
// credential, resource or operation policy.
func requireTenantAdmin(ctx context.Context, tx *sql.Tx, actor Principal) error {
	if actor.MemberID == "" || actor.IsApplication() {
		return tenantAdminRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		actor.TenantID, actor.MemberID).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

func tenantAdminSubject(ctx context.Context, tx *sql.Tx, actor Principal) (authz.Subject, error) {
	if err := requireTenantAdmin(ctx, tx, actor); err != nil {
		return authz.Subject{}, err
	}
	return actor.AuthorizationSubject()
}

// The directory protects membership. The account and grant locks also cover
// platform-wide suspension and a change to the direct tenant role.
func lockTenantAdminSubject(ctx context.Context, tx *sql.Tx, actor Principal) (authz.Subject, error) {
	if actor.MemberID == "" || actor.IsApplication() {
		return authz.Subject{}, tenantAdminRequired()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return authz.Subject{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT account.id
		FROM tenant_members member JOIN users account ON account.id = member.user_id
		WHERE (member.tenant_id, member.id) = ($1, $2) FOR SHARE OF account`, actor.TenantID, actor.MemberID); err != nil {
		return authz.Subject{}, err
	}
	var grantMemberID string
	err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
		WHERE (tenant_id, member_id) = ($1, $2) FOR SHARE`, actor.TenantID, actor.MemberID).Scan(&grantMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.Subject{}, tenantAdminRequired()
	}
	if err != nil {
		return authz.Subject{}, err
	}
	return tenantAdminSubject(ctx, tx, actor)
}

func requireTenantManagement(ctx context.Context, tx *sql.Tx, actor Principal) error {
	subject, err := tenantAdminSubject(ctx, tx, actor)
	if err != nil {
		return err
	}
	_, err = authz.NewTenantContext(tx, subject, actor.TenantID, tenantManagePermission)
	return err
}

func requireTenantManagementWrite(ctx context.Context, tx *sql.Tx, actor Principal) error {
	// Tenant-only mutations have no project lock to serialize against deactivation.
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return err
	}
	return requireTenantManagement(ctx, tx, actor)
}

func authorizeApplicationManagement(ctx context.Context, tx *sql.Tx, actor Principal, write bool) (authz.Context, error) {
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
			return authz.Context{}, err
		}
	}
	subject, err := tenantAdminSubject(ctx, tx, actor)
	if err != nil {
		return authz.Context{}, err
	}
	return authz.NewTenantContext(tx, subject, actor.TenantID, applicationManagePermission)
}
