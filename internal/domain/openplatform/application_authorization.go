package openplatform

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
)

const (
	applicationManagePermission             = "application.manage"
	applicationProjectGrantManagePermission = "application_project_grant.manage"
)

func tenantAdminRequired() error {
	return errs.Forbidden(errs.CodeTenantAdminRequired, "需要租户管理员权限")
}

func missingProject() error {
	return errs.Concealed(errs.CodeProjectNotFound, "项目不存在或无法访问")
}

const tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

func requireTenantAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member {
		return tenantAdminRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`, subject.TenantID(), subject.MemberID()).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errs.Concealed("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func lockTenantAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member {
		return tenantAdminRequired()
	}
	if err := lockTenantDirectory(ctx, tx, subject.TenantID()); err != nil {
		return err
	}
	// Hold account and grant rows before rechecking authority. Tenant
	// membership changes already conflict with the shared directory lock.
	if _, err := tx.ExecContext(ctx, `SELECT account.id
		FROM tenant_members member JOIN users account ON account.id = member.user_id
		WHERE (member.tenant_id, member.id) = ($1, $2) FOR SHARE OF account`, subject.TenantID(), subject.MemberID()); err != nil {
		return err
	}
	var memberID string
	err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
		WHERE (tenant_id, member_id) = ($1, $2) FOR SHARE`, subject.TenantID(), subject.MemberID()).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return tenantAdminRequired()
	}
	if err != nil {
		return err
	}
	return requireTenantAdmin(ctx, tx, subject)
}

func authorizeApplicationManagement(ctx context.Context, tx *sql.Tx, subject authz.Subject, write bool) (authz.Context, error) {
	if subject.Kind() != authz.Member {
		return authz.Context{}, tenantAdminRequired()
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, subject.TenantID()); err != nil {
			return authz.Context{}, err
		}
	}
	if err := requireTenantAdmin(ctx, tx, subject); err != nil {
		return authz.Context{}, err
	}
	return authz.NewTenantContext(tx, subject, subject.TenantID(), applicationManagePermission)
}

func lockProjectAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) error {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT m.role
		FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id,p.id)
		AND m.member_id = $2 AND `+tenantMemberActiveSQL+` FOR UPDATE OF p, m`,
		subject.TenantID(), subject.MemberID(), projectID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return missingProject()
	}
	if err != nil {
		return err
	}
	// The statement might have waited for lifecycle or membership changes.
	// Check the active scope and member again after taking the locks.
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$3) AND `+tenantMemberActiveSQL,
		subject.TenantID(), subject.MemberID(), projectID).Scan(&active); err != nil {
		return err
	}
	if !active {
		return missingProject()
	}
	switch role {
	case "admin":
		return nil
	case "viewer":
		return errs.Forbidden(errs.CodeProjectReadOnly, "当前成员没有项目写权限")
	default:
		return errs.Forbidden("project_admin_required", "需要项目管理员权限")
	}
}
