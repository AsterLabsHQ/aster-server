package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	platformid "ones.local/backend/internal/platform/id"
)

// CreateTenantMemberInput describes a person, who signs in with a local login, an OIDC subject or both,
// or an agent, which has no account and acts only through member access tokens.
type CreateTenantMemberInput struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Nickname string `json:"nickname"`
	Login    string `json:"login"`
	Issuer   string `json:"-"`
	Subject  string `json:"subject"`
}

func (s *Service) TenantMembers(ctx context.Context, actor authz.Subject) ([]TenantMember, error) {
	var result []TenantMember
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, tenantDirectoryQuery+` ORDER BY COALESCE(m.name, u.nickname, u.name), m.id`, actor.TenantID())
		if err != nil {
			return err
		}
		members, err := platformdb.ScanRows(rows, scanTenantDirectoryMember)
		if err != nil {
			return err
		}
		result = members
		return nil
	})
	return result, err
}

func (s *Service) TenantMember(ctx context.Context, actor authz.Subject, memberID string) (TenantMember, error) {
	var result TenantMember
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID(), memberID)
		if err != nil {
			return err
		}
		if err := loadTenantMemberProfile(ctx, tx, &member); err != nil {
			return err
		}
		result = member
		return nil
	})
	return result, err
}

func (s *Service) CreateTenantMember(ctx context.Context, actor authz.Subject, requestID string, input CreateTenantMemberInput) (TenantMember, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return TenantMember{}, invalid("invalid_tenant_member_name", "成员名称须为 1 至 120 字")
	}
	input.Nickname = strings.TrimSpace(input.Nickname)
	if input.Nickname != "" && (input.Kind != MemberKindHuman || !configText(input.Nickname, 120)) {
		return TenantMember{}, invalid("invalid_member_nickname", "人员账号的昵称最多 120 字")
	}
	switch input.Kind {
	case MemberKindAgent:
		if input.Login != "" || input.Subject != "" {
			return TenantMember{}, invalid("invalid_tenant_member_sign_in", "智能体成员没有登录身份，只能使用成员访问令牌")
		}
	case MemberKindHuman:
		if input.Login == "" && input.Subject == "" {
			return TenantMember{}, invalid("invalid_tenant_member_sign_in", "请为成员指定登录名或企业身份")
		}
		if input.Login != "" {
			login, ok := normalizeLogin(input.Login)
			if !ok {
				return TenantMember{}, invalidLogin()
			}
			input.Login = login
		}
		if input.Subject != "" {
			if err := validateMemberOIDCIdentity(input.Issuer, input.Subject); err != nil {
				return TenantMember{}, err
			}
		}
	default:
		return TenantMember{}, invalid("invalid_tenant_member_kind", "成员类型须为 human 或 agent")
	}
	if actor.Kind() != authz.Member {
		return TenantMember{}, tenantAdminRequired()
	}
	// The account lookup needs a fresh snapshot after waiting for the identity lock.
	var result TenantMember
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		memberID, err := platformid.NewString()
		if err != nil {
			return err
		}
		if input.Kind == MemberKindAgent {
			_, err = tx.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ($1, $2, 'agent', $3)`,
				actor.TenantID(), memberID, input.Name)
		} else {
			err = createHumanTenantMember(ctx, tx, actor, memberID, input)
		}
		if err != nil {
			return err
		}
		member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID(), memberID)
		if err != nil {
			return err
		}
		if err := appendTenantMemberAudit(ctx, tx, actor, requestID, member, "provisioned", []string{"status"}); err != nil {
			return err
		}
		result = member
		return nil
	})
	return result, err
}

// A person joining through an OIDC identity that already has an account reuses that account. A local
// login always opens a new account, so naming someone else's login can never attach or take over theirs.
func createHumanTenantMember(ctx context.Context, tx *sql.Tx, actor authz.Subject, memberID string, input CreateTenantMemberInput) error {
	tenantID := actor.TenantID()
	var userID uuid.UUID
	existingAccount := false
	if input.Subject != "" {
		if err := lockMemberOIDCIdentity(ctx, tx, input.Issuer, input.Subject); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM member_oidc_identities WHERE (issuer, subject) = ($1, $2)`,
			input.Issuer, input.Subject).Scan(&userID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		existingAccount = err == nil
	}
	if existingAccount && input.Login != "" {
		return conflict("member_account_exists", "该企业身份已有账号，不能再为其指定登录名")
	}
	if existingAccount && input.Nickname != "" {
		return conflict("existing_account_profile", "该企业身份已有账号，不能为其重新指定全局昵称")
	}
	if existingAccount {
		// Serialize membership changes against administrator-managed account credentials.
		active, err := lockUserAccount(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !active {
			return conflict("member_account_inactive", "该成员的全局账号未启用")
		}
	} else {
		var err error
		if userID, err = platformid.NewUUIDv7(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO users
			(id, name, nickname, creation_source, created_by_user_id, created_by_tenant_id, created_by_member_id)
			VALUES ($1, $2, NULLIF($3, ''), 'tenant_admin',
				(SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($4, $5)), $4, $5)`,
			userID, input.Name, input.Nickname, tenantID, actor.MemberID()); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id) VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, user_id) DO NOTHING`, tenantID, memberID, userID)
	if err != nil {
		return err
	}
	if created, err := result.RowsAffected(); err != nil {
		return err
	} else if created == 0 {
		return conflict("tenant_member_already_exists", "此身份已有租户成员记录")
	}
	if input.Subject != "" {
		if err := bindMemberOIDC(ctx, tx, tenantID, memberID, input.Issuer, input.Subject); err != nil {
			return err
		}
	}
	if input.Login != "" {
		return setPasswordLogin(ctx, tx, userID, input.Login)
	}
	return nil
}

func (s *Service) SetTenantMemberActive(ctx context.Context, actor authz.Subject, requestID, memberID string, active bool) (TenantMember, error) {
	for {
		member, err := s.setTenantMemberActive(ctx, actor, requestID, memberID, active)
		if !errors.Is(err, errOrganizationDirectoryLocksBusy) {
			return member, err
		}
		select {
		case <-ctx.Done():
			return TenantMember{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (s *Service) setTenantMemberActive(ctx context.Context, actor authz.Subject, requestID, memberID string, active bool) (TenantMember, error) {
	if actor.Kind() != authz.Member {
		return TenantMember{}, tenantAdminRequired()
	}
	var result TenantMember
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID(), memberID)
		if err != nil {
			return err
		}
		if member.Active == active {
			result = member
			return nil
		}
		if member.LeftAt != nil {
			return conflict("tenant_member_rejoin_required", "已离职成员需要重新办理加入")
		}
		// A reporting intermediary can affect projects it does not belong to.
		var participatesInReporting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_member_reporting_lines
			WHERE tenant_id = $1 AND (member_id = $2 OR manager_id = $2))`, actor.TenantID(), member.ID).
			Scan(&participatesInReporting); err != nil {
			return err
		}
		if participatesInReporting {
			if err := lockOrganizationReportingProjects(ctx, tx, actor.TenantID()); err != nil {
				return err
			}
		}
		if active {
			_, err := tx.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = NULL WHERE tenant_id = $1 AND id = $2`, actor.TenantID(), memberID)
			if err != nil {
				return err
			}
		} else if err := s.deactivateTenantMember(ctx, tx, actor, requestID, member); err != nil {
			return err
		}
		member, err = loadTenantDirectoryMember(ctx, tx, actor.TenantID(), memberID)
		if err != nil {
			return err
		}
		action := "suspended"
		if active {
			action = "resumed"
		}
		if err := appendTenantMemberAudit(ctx, tx, actor, requestID, member, action, []string{"status"}); err != nil {
			return err
		}
		result = member
		return nil
	})
	return result, err
}

type tenantMemberRole struct {
	id   string
	role string
}

func scanTenantMemberRole(row platformdb.RowScanner) (tenantMemberRole, error) {
	var item tenantMemberRole
	err := row.Scan(&item.id, &item.role)
	return item, err
}

func (s *Service) deactivateTenantMember(ctx context.Context, tx *sql.Tx, actor authz.Subject, requestID string, member TenantMember) error {
	if member.TenantAdmin {
		var anotherAdmin bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
			JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
			LEFT JOIN users account ON account.id = m.user_id
			WHERE a.tenant_id = $1 AND a.member_id <> $2 AND m.disabled_at IS NULL
			AND (m.user_id IS NULL OR account.status = 'active'))`, actor.TenantID(), member.ID).Scan(&anotherAdmin); err != nil {
			return err
		}
		if !anotherAdmin {
			return conflict("last_tenant_admin", "组织至少需要保留一位启用的管理员")
		}
	}
	// Keep the existing project-to-space order used by commands that lock both.
	projectRows, err := tx.QueryContext(ctx, `SELECT p.id, m.role FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 ORDER BY p.id FOR UPDATE OF p`, actor.TenantID(), member.ID)
	if err != nil {
		return err
	}
	projects, err := platformdb.ScanRows(projectRows, scanTenantMemberRole)
	if err != nil {
		return err
	}
	for _, project := range projects {
		if project.role == "admin" {
			if err := requireAnotherProjectAdmin(ctx, tx, actor.TenantID(), project.id, member.ID); err != nil {
				return err
			}
		}
	}
	spaceRows, err := tx.QueryContext(ctx, `SELECT s.id, m.role FROM spaces s
		JOIN space_effective_members m ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE s.tenant_id = $1 AND m.member_id = $2 AND m.role = 'admin' ORDER BY s.id FOR UPDATE OF s`, actor.TenantID(), member.ID)
	if err != nil {
		return err
	}
	spaces, err := platformdb.ScanRows(spaceRows, scanTenantMemberRole)
	if err != nil {
		return err
	}
	for _, space := range spaces {
		if err := requireAnotherSpaceAdmin(ctx, tx, actor.TenantID(), space.id, member.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = clock_timestamp()
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID(), member.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at = clock_timestamp()
		WHERE tenant_id = $1 AND member_id = $2 AND revoked_at IS NULL`, actor.TenantID(), member.ID); err != nil {
		return err
	}
	if member.Kind == MemberKindHuman {
		if _, err := tx.ExecContext(ctx, `UPDATE member_access_tokens SET revoked_at = GREATEST(clock_timestamp(), created_at)
			WHERE tenant_id = $1 AND member_id = $2 AND revoked_at IS NULL`, actor.TenantID(), member.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_password_setups SET revoked_at = GREATEST(clock_timestamp(), created_at)
			WHERE tenant_id = $1 AND member_id = $2 AND consumed_at IS NULL AND revoked_at IS NULL`, actor.TenantID(), member.ID); err != nil {
			return err
		}
	}
	if len(projects) != 0 && s.deactivateProjectMember == nil {
		return errors.New("identity: project member deactivation is not configured")
	}
	for _, project := range projects {
		if err := s.deactivateProjectMember(ctx, tx, actor, requestID, project.id, member.ID); err != nil {
			return err
		}
	}
	return nil
}

func requireAnotherProjectAdmin(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	var anotherAdmin bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN users account ON account.id = m.user_id
		WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND pm.member_id <> $3 AND pm.role = 'admin'
		AND m.disabled_at IS NULL AND (m.user_id IS NULL OR account.status = 'active'))`,
		tenantID, projectID, memberID).Scan(&anotherAdmin)
	if err != nil {
		return err
	}
	if !anotherAdmin {
		return conflict("last_project_admin", "项目至少需要保留一位管理员")
	}
	return nil
}

func requireAnotherSpaceAdmin(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_effective_members
		WHERE (tenant_id,space_id)=($1,$2) AND role='admin' AND ($3='' OR member_id<>$3))`,
		tenantID, spaceID, memberID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return conflict("last_space_admin", "空间至少需要保留一位管理员")
	}
	return nil
}
