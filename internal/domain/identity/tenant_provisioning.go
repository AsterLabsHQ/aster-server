package identity

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	platformid "ones.local/backend/internal/platform/id"
)

var tenantSlugPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// CreateTenantInput names a new organization and the person who administers it first.
type CreateTenantInput struct {
	Slug       string
	Name       string
	AdminLogin string
	AdminName  string
}

// CreatedTenant carries the link with which the first administrator chooses a password.
type CreatedTenant struct {
	TenantID string
	Setup    PasswordSetup
}

// ProvisionTenant is a trusted operator command; it is not reachable via the application API.
func (s *Service) ProvisionTenant(ctx context.Context, input CreateTenantInput) (CreatedTenant, error) {
	input.Name, input.AdminName = strings.TrimSpace(input.Name), strings.TrimSpace(input.AdminName)
	if !tenantSlugPattern.MatchString(input.Slug) {
		return CreatedTenant{}, invalid("invalid_tenant_slug", "组织标识须以小写字母开头，只含小写字母、数字和连字符，最长 63 个字符")
	}
	if !configText(input.Name, 120) || !configText(input.AdminName, 120) {
		return CreatedTenant{}, invalid("invalid_tenant_name", "组织名称和管理员姓名不能为空，且不超过 120 个字符")
	}
	login, ok := normalizeLogin(input.AdminLogin)
	if !ok {
		return CreatedTenant{}, invalidLogin()
	}
	tenantID, err := platformid.NewString()
	if err != nil {
		return CreatedTenant{}, err
	}
	memberID, err := platformid.NewString()
	if err != nil {
		return CreatedTenant{}, err
	}
	userID, err := platformid.NewUUIDv7()
	if err != nil {
		return CreatedTenant{}, err
	}
	var result CreatedTenant
	err = s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH tenant AS (
				INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3)
			), account AS (
				INSERT INTO users (id, name, creation_source) VALUES ($5, $6, 'operator')
			)
			INSERT INTO tenant_members (tenant_id, id, user_id) VALUES ($1, $4, $5)`,
			tenantID, input.Name, input.Slug, memberID, userID, input.AdminName)
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "tenants_slug_key" {
			return conflict("tenant_slug_taken", "该组织标识已被使用")
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id) VALUES ($1, $2)`, tenantID, memberID); err != nil {
			return err
		}
		if err := savePasswordLogin(ctx, tx, userID, login); err != nil {
			return err
		}
		setup, err := createPasswordSetup(ctx, tx, userID, tenantID, memberID, "")
		if err != nil {
			return err
		}
		setup.Login = login
		result = CreatedTenant{TenantID: tenantID, Setup: setup}
		return nil
	})
	return result, err
}

// OperatorPasswordSetup is the trusted operator's way to let a person back in, for instance
// when an organization's only administrator has lost their password.
func (s *Service) OperatorPasswordSetup(ctx context.Context, tenantID, memberID string) (PasswordSetup, error) {
	var result PasswordSetup
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		userID, member, err := passwordLoginMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if member.Login == nil {
			return conflict("member_login_required", "请先为该成员指定登录名")
		}
		setup, err := createPasswordSetup(ctx, tx, userID, tenantID, memberID, "")
		if err != nil {
			return err
		}
		setup.Login = *member.Login
		result = setup
		return nil
	})
	return result, err
}

// GrantTenantAdmin is a trusted operator command; it is not reachable via the application API.
func (s *Service) GrantTenantAdmin(ctx context.Context, tenantID, memberID string) error {
	return s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
			return err
		}
		var exists bool
		err := tx.QueryRowContext(ctx, `WITH member AS (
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
		return nil
	})
}
