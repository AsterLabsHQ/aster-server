package openplatform

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/authzsql"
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

const tenantMemberActiveSQL = authzsql.TenantMemberActiveSQL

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
	_, err := authzread.RequireConfigAdmin(ctx, tx, subject, projectID, true)
	return err
}
