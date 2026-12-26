package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

const maxAccountCreatedOrganizations = 3

// CreateTenantInput identifies the first owner by verified personal email or a new managed login.
type CreateTenantInput struct {
	Slug         string
	Name         string
	OwnerEmail   string
	OwnerLogin   string
	OwnerName    string
	SingleTenant bool
}

// CreatedTenant includes an initial setup invitation for a newly created owner account.
type CreatedTenant struct {
	TenantID string
	MemberID string
	Setup    identitybiz.PasswordSetup
}

// CreateTenant initializes a tenant and its first owner in the same transaction.
func (s *Service) CreateTenant(ctx context.Context, input CreateTenantInput) (CreatedTenant, error) {
	name, err := validateTenantIdentity(input.Slug, input.Name)
	if err != nil {
		return CreatedTenant{}, err
	}
	input.Name, input.OwnerName = name, strings.TrimSpace(input.OwnerName)
	if !configText(input.OwnerName, 120) {
		return CreatedTenant{}, invalid("invalid_tenant_name", "组织名称和所有者姓名不能为空，且不超过 120 个字符")
	}
	if (input.OwnerEmail == "") == (input.OwnerLogin == "") {
		return CreatedTenant{}, invalid("invalid_tenant_owner", "创建组织时须提供所有者邮箱或托管登录名")
	}
	personal := input.OwnerEmail != ""
	var login string
	var ok bool
	if personal {
		login, ok = identitybiz.NormalizeContact("email", input.OwnerEmail)
		if !ok {
			return CreatedTenant{}, invalidAccountContact()
		}
	} else {
		login, ok = identitybiz.NormalizeLogin(input.OwnerLogin)
		if !ok {
			return CreatedTenant{}, invalidLogin()
		}
	}
	tenantID, err := platformid.NewString()
	if err != nil {
		return CreatedTenant{}, err
	}
	memberID, err := platformid.NewString()
	if err != nil {
		return CreatedTenant{}, err
	}
	var result CreatedTenant
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := insertTenantTx(ctx, tx, tenantID, input.Name, input.Slug, uuid.NullUUID{}, input.SingleTenant); err != nil {
			return err
		}
		userID, created, err := provisionTenantOwner(ctx, tx, tenantID, input.OwnerName, login, personal)
		if err != nil {
			return err
		}
		if err := attachTenantOwnerTx(ctx, tx, tenantID, memberID, userID); err != nil {
			return err
		}
		result = CreatedTenant{TenantID: tenantID, MemberID: memberID}
		if !created {
			return nil
		}
		if personal {
			result.Setup, err = issueOperatorPersonalSetup(ctx, tx, userID, login)
			return err
		}
		if err := setManagedLogin(ctx, tx, tenantID, userID, login); err != nil {
			return err
		}
		result.Setup, err = issuePasswordSetup(ctx, tx, userID, tenantID, memberID, "")
		result.Setup.Login = login
		return err
	})
	if err != nil {
		return CreatedTenant{}, err
	}
	return result, nil
}

// CreateAccountOrganization lets an active personal account create an
// organization and become its owner under platform creation and limit rules.
func (s *Service) CreateAccountOrganization(ctx context.Context, accountToken, requestID string, singleAddress bool, input identitybiz.CreateAccountOrganizationInput) (identitybiz.CreatedAccountOrganization, error) {
	session, err := s.ResolveAccountSession(ctx, accountToken)
	if err != nil {
		return identitybiz.CreatedAccountOrganization{}, err
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return identitybiz.CreatedAccountOrganization{}, invalidAccountSession()
	}
	name, err := validateTenantIdentity(input.Slug, input.Name)
	if err != nil {
		return identitybiz.CreatedAccountOrganization{}, err
	}
	tenantID, err := platformid.NewString()
	if err != nil {
		return identitybiz.CreatedAccountOrganization{}, err
	}
	memberID, err := platformid.NewString()
	if err != nil {
		return identitybiz.CreatedAccountOrganization{}, err
	}
	var result identitybiz.CreatedAccountOrganization
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Lock the user row before counting so parallel requests cannot pass the creator limit.
		var active, personal bool
		err := tx.QueryRowContext(ctx, `SELECT status='active', managed_by_tenant_id IS NULL
			FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID).Scan(&active, &personal)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (!active || !personal)) {
			return invalidAccountSession()
		}
		if err != nil {
			return err
		}
		if err := requireAccountSession(ctx, tx, userID, accountToken, false); err != nil {
			return err
		}
		var isPlatformAdmin bool
		err = tx.QueryRowContext(ctx, `SELECT true FROM platform_admins WHERE user_id=$1 FOR SHARE`, userID).Scan(&isPlatformAdmin)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		if err != nil {
			return err
		}
		settings, err := loadPlatformSettingsForShareTx(ctx, tx, singleAddress)
		if err != nil {
			return err
		}
		if !isPlatformAdmin && settings.OrganizationCreation != identitybiz.OrganizationCreationAnyAccount {
			return errs.Forbidden("organization_creation_disabled", "当前仅限平台管理员创建组织")
		}
		if !isPlatformAdmin {
			var createdCount int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenants WHERE created_by_user_id=$1`, userID).Scan(&createdCount); err != nil {
				return err
			}
			if createdCount >= maxAccountCreatedOrganizations {
				return conflict("organization_limit_reached", "每个账号最多创建 3 个组织")
			}
		}
		if err := insertTenantTx(ctx, tx, tenantID, name, input.Slug, uuid.NullUUID{UUID: userID, Valid: true}, singleAddress); err != nil {
			return err
		}
		if err := attachTenantOwnerTx(ctx, tx, tenantID, memberID, userID); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, tenantID, memberID, requestID, "organization_created", nil, map[string]any{
			"name":            name,
			"slug":            input.Slug,
			"createdByUserId": userID.String(),
		}); err != nil {
			return err
		}
		result = identitybiz.CreatedAccountOrganization{
			TenantID: tenantID,
			MemberID: memberID,
			Slug:     input.Slug,
		}
		return nil
	})
	if err != nil {
		return identitybiz.CreatedAccountOrganization{}, err
	}
	return result, nil
}

// Existing tenants must keep resolving even when their names become reserved.
func reservedTenantSlug(slug string) bool {
	switch slug {
	case "static", "assets", "cdn", "mail", "smtp", "app",
		"login", "sso", "auth", "status", "help", "docs",
		"support", "platform", "system", "root":
		return true
	}
	return false
}

func validateTenantIdentity(slug, name string) (string, error) {
	name = strings.TrimSpace(name)
	if !conf.ValidTenantSlug(slug) || reservedTenantSlug(slug) {
		return "", invalid("invalid_tenant_slug", "请输入非保留的组织标识，使用小写字母、数字和内部连字符，最长 63 个字符")
	}
	if !configText(name, 120) {
		return "", invalid("invalid_tenant_name", "组织名称不能为空，且不超过 120 个字符")
	}
	return name, nil
}

func requireUninitializedSingleTenant(ctx context.Context, tx *sql.Tx) error {
	// Demo provisioning takes the same lock before creating its tenant.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261212,1)`); err != nil {
		return err
	}
	var present bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenants)`).Scan(&present); err != nil {
		return err
	}
	if present {
		return conflict("single_tenant_limit", "单域名模式只允许一个组织")
	}
	return nil
}

func insertTenantTx(ctx context.Context, tx *sql.Tx, tenantID, name, slug string, createdBy uuid.NullUUID, singleTenant bool) error {
	if singleTenant {
		if err := requireUninitializedSingleTenant(ctx, tx); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tenants (id,name,slug,created_by_user_id) VALUES ($1,$2,$3,$4)`,
		tenantID, name, slug, createdBy)
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "tenants_slug_key" {
		return conflict("tenant_slug_taken", "该组织标识已被使用")
	}
	return err
}

func attachTenantOwnerTx(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,$2,$3)`,
		tenantID, memberID, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,'owner')`,
		tenantID, memberID)
	return err
}

func provisionTenantOwner(ctx context.Context, tx *sql.Tx, tenantID, name, login string, personal bool) (uuid.UUID, bool, error) {
	if personal {
		return findOrCreateOperatorAccount(ctx, tx, login, name)
	}
	userID, err := platformid.NewUUIDv7()
	if err != nil {
		return uuid.Nil, false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO users (id,name,creation_source,managed_by_tenant_id) VALUES ($1,$2,'operator',$3)`,
		userID, name, tenantID)
	return userID, true, err
}

// OperatorPasswordSetup issues a new setup link for an organization's managed account.
func (s *Service) OperatorPasswordSetup(ctx context.Context, tenantID, memberID string) (identitybiz.PasswordSetup, error) {
	var result identitybiz.PasswordSetup
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		userID, member, err := passwordLoginMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if member.Login == nil {
			return conflict("member_login_required", "请先为该成员指定托管登录名")
		}
		result, err = issuePasswordSetup(ctx, tx, userID, tenantID, memberID, "")
		result.Login = *member.Login
		return err
	})
	if err != nil {
		return identitybiz.PasswordSetup{}, err
	}
	return result, nil
}
