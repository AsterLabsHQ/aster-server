package store

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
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

// CreateTenant is a trusted operator command; it is not reachable via the application API.
func (s *Store) CreateTenant(ctx context.Context, input CreateTenantInput) (CreatedTenant, error) {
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
	tenantID, err := newSystemID()
	if err != nil {
		return CreatedTenant{}, err
	}
	memberID, err := newSystemID()
	if err != nil {
		return CreatedTenant{}, err
	}
	userID, err := newSystemUUID()
	if err != nil {
		return CreatedTenant{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CreatedTenant{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `WITH tenant AS (
			INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3)
		), account AS (
			INSERT INTO users (id, name, creation_source) VALUES ($5, $6, 'operator')
		)
		INSERT INTO tenant_members (tenant_id, id, user_id) VALUES ($1, $4, $5)`,
		tenantID, input.Name, input.Slug, memberID, userID, input.AdminName)
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "tenants_slug_key" {
		return CreatedTenant{}, conflict("tenant_slug_taken", "该组织标识已被使用")
	}
	if err != nil {
		return CreatedTenant{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id) VALUES ($1, $2)`, tenantID, memberID); err != nil {
		return CreatedTenant{}, err
	}
	if err := setPasswordLogin(ctx, tx, userID, login); err != nil {
		return CreatedTenant{}, err
	}
	setup, err := issuePasswordSetup(ctx, tx, userID, tenantID, memberID, "")
	if err != nil {
		return CreatedTenant{}, err
	}
	setup.Login = login
	return CreatedTenant{TenantID: tenantID, Setup: setup}, tx.Commit()
}

// OperatorPasswordSetup is the trusted operator's way to let a person back in, for instance
// when an organization's only administrator has lost their password.
func (s *Store) OperatorPasswordSetup(ctx context.Context, tenantID, memberID string) (PasswordSetup, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PasswordSetup{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
		return PasswordSetup{}, err
	}
	userID, member, err := passwordLoginMember(ctx, tx, tenantID, memberID)
	if err != nil {
		return PasswordSetup{}, err
	}
	if member.Login == nil {
		return PasswordSetup{}, conflict("member_login_required", "请先为该成员指定登录名")
	}
	setup, err := issuePasswordSetup(ctx, tx, userID, tenantID, memberID, "")
	if err != nil {
		return PasswordSetup{}, err
	}
	setup.Login = *member.Login
	return setup, tx.Commit()
}
