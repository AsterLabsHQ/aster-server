package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

const PasswordSetupTokenPrefix = "ones_setup_"

type PasswordSetup struct {
	TenantID  string    `json:"-"`
	MemberID  string    `json:"memberId"`
	Login     string    `json:"login"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type PasswordSetupInvitation struct {
	TenantName string    `json:"tenantName"`
	MemberName string    `json:"memberName"`
	Login      string    `json:"login"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

type AccountPasswordSetupInvitation struct {
	Name      string    `json:"name"`
	Login     string    `json:"login"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func invalidPasswordSetup() error {
	return errs.NotFound("invalid_password_setup", "密码设置链接无效、已使用或已过期")
}

func passwordLoginMember(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (uuid.UUID, TenantMember, error) {
	member, err := loadTenantDirectoryMember(ctx, tx, tenantID, memberID)
	if err != nil {
		return uuid.Nil, TenantMember{}, err
	}
	if member.Kind != MemberKindHuman {
		return uuid.Nil, TenantMember{}, errs.Conflict("member_has_no_account", "智能体成员没有登录账号")
	}
	if !member.Active {
		return uuid.Nil, TenantMember{}, errs.Conflict("tenant_member_inactive", "该成员已停用")
	}
	var userID uuid.UUID
	var managed sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT m.user_id,u.managed_by_tenant_id
		FROM tenant_members m JOIN users u ON u.id=m.user_id
		WHERE (m.tenant_id,m.id)=($1,$2) FOR NO KEY UPDATE OF m`, tenantID, memberID).Scan(&userID, &managed)
	if err != nil {
		return uuid.Nil, TenantMember{}, err
	}
	if !managed.Valid || managed.String != tenantID {
		return uuid.Nil, TenantMember{}, tenantAdminRequired()
	}
	if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
		return uuid.Nil, TenantMember{}, err
	}
	return userID, member, nil
}

func requireManagedCredentialAuthority(ctx context.Context, tx *sql.Tx, tenantID, actorID, targetID string) error {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_admins issuer
		JOIN tenant_members im ON (im.tenant_id,im.id)=(issuer.tenant_id,issuer.member_id)
		JOIN users iu ON iu.id=im.user_id
		LEFT JOIN tenant_admins target ON (target.tenant_id,target.member_id)=($1,$3)
		WHERE (issuer.tenant_id,issuer.member_id)=($1,$2)
		AND im.disabled_at IS NULL AND im.left_at IS NULL AND iu.status='active'
		AND (issuer.role='owner' OR target.member_id IS NULL)
	)`, tenantID, actorID, targetID).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

func (s *Service) SetTenantMemberLogin(ctx context.Context, actor authz.Subject, memberID, rawLogin string) (TenantMember, error) {
	login, ok := normalizeLogin(rawLogin)
	if !ok {
		return TenantMember{}, invalidLogin()
	}
	if actor.Kind() != authz.Member {
		return TenantMember{}, tenantAdminRequired()
	}
	tenantID := actor.TenantID()
	var result TenantMember
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		userID, _, err := passwordLoginMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if err := requireManagedCredentialAuthority(ctx, tx, tenantID, actor.MemberID(), memberID); err != nil {
			return err
		}
		if err := setManagedLogin(ctx, tx, tenantID, userID, login); err != nil {
			return err
		}
		result, err = loadTenantDirectoryMember(ctx, tx, tenantID, memberID)
		return err
	})
	return result, err
}

func (s *Service) IssuePasswordSetup(ctx context.Context, actor authz.Subject, memberID string) (PasswordSetup, error) {
	if actor.Kind() != authz.Member {
		return PasswordSetup{}, tenantAdminRequired()
	}
	tenantID := actor.TenantID()
	var result PasswordSetup
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		userID, member, err := passwordLoginMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		if err := requireManagedCredentialAuthority(ctx, tx, tenantID, actor.MemberID(), memberID); err != nil {
			return err
		}
		if member.Login == nil {
			return conflict("member_login_required", "请先为该成员指定登录名")
		}
		result, err = issuePasswordSetup(ctx, tx, userID, tenantID, memberID, actor.MemberID())
		result.Login = *member.Login
		return err
	})
	return result, err
}

func issuePasswordSetup(ctx context.Context, tx *sql.Tx, userID uuid.UUID, tenantID, memberID, issuerMemberID string) (PasswordSetup, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE account_setups SET revoked_at=GREATEST(clock_timestamp(),created_at)
		WHERE user_id=$1 AND consumed_at IS NULL AND revoked_at IS NULL`, userID); err != nil {
		return PasswordSetup{}, err
	}
	result := PasswordSetup{TenantID: tenantID, MemberID: memberID, Token: newOpaqueCredential(PasswordSetupTokenPrefix)}
	digest := sha256.Sum256([]byte(result.Token))
	err := tx.QueryRowContext(ctx, `INSERT INTO account_setups
		(digest,user_id,tenant_id,member_id,issued_by_member_id,expires_at)
		VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),clock_timestamp()+interval '72 hours')
		RETURNING expires_at`, digest[:], userID, tenantID, memberID, issuerMemberID).Scan(&result.ExpiresAt)
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

const openPasswordSetupSQL = `p.digest=$1 AND p.revoked_at IS NULL AND p.consumed_at IS NULL
	AND p.expires_at>statement_timestamp()`

const managedPasswordSetupSQL = `FROM account_setups p
	JOIN users u ON (u.id,u.managed_by_tenant_id)=(p.user_id,p.tenant_id)
	JOIN tenant_members m ON (m.tenant_id,m.id,m.user_id)=(p.tenant_id,p.member_id,p.user_id)
	JOIN tenants t ON t.id=p.tenant_id
	JOIN managed_logins l ON (l.tenant_id,l.user_id)=(p.tenant_id,p.user_id)
	WHERE ` + openPasswordSetupSQL + ` AND p.tenant_id=$2 AND m.disabled_at IS NULL AND m.left_at IS NULL
	AND u.status='active' AND (p.issued_by_member_id IS NULL OR EXISTS (
		SELECT 1 FROM tenant_admins a
		JOIN tenant_members im ON (im.tenant_id,im.id)=(a.tenant_id,a.member_id)
		JOIN users iu ON iu.id=im.user_id
		LEFT JOIN tenant_admins target ON (target.tenant_id,target.member_id)=(p.tenant_id,p.member_id)
		WHERE (a.tenant_id,a.member_id)=(p.tenant_id,p.issued_by_member_id)
		AND im.disabled_at IS NULL AND im.left_at IS NULL AND iu.status='active'
		AND (a.role='owner' OR target.member_id IS NULL)
	))`

func (s *Service) MemberPasswordSetup(ctx context.Context, tenantID, token string) (PasswordSetupInvitation, error) {
	if tenantID == "" || !validOpaqueCredential(token, PasswordSetupTokenPrefix) {
		return PasswordSetupInvitation{}, invalidPasswordSetup()
	}
	digest := sha256.Sum256([]byte(token))
	var result PasswordSetupInvitation
	err := s.tx.DB().QueryRowContext(ctx, `SELECT t.name,COALESCE(m.name,u.nickname,u.name),l.login,p.expires_at
		`+managedPasswordSetupSQL, digest[:], tenantID).Scan(&result.TenantName, &result.MemberName, &result.Login, &result.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PasswordSetupInvitation{}, invalidPasswordSetup()
	}
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

const personalPasswordSetupSQL = `FROM account_setups p JOIN users u ON u.id=p.user_id
	WHERE ` + openPasswordSetupSQL + ` AND p.tenant_id IS NULL AND p.issued_by_member_id IS NULL
	AND u.managed_by_tenant_id IS NULL AND u.status='active'`

func (s *Service) AccountPasswordSetup(ctx context.Context, token string) (AccountPasswordSetupInvitation, error) {
	if !validOpaqueCredential(token, PasswordSetupTokenPrefix) {
		return AccountPasswordSetupInvitation{}, invalidPasswordSetup()
	}
	digest := sha256.Sum256([]byte(token))
	var result AccountPasswordSetupInvitation
	err := s.tx.DB().QueryRowContext(ctx, `SELECT COALESCE(u.nickname,u.name), COALESCE((
		SELECT normalized_value FROM account_contacts WHERE user_id=u.id
		ORDER BY kind,normalized_value COLLATE "C" LIMIT 1),''),
		p.expires_at `+personalPasswordSetupSQL, digest[:]).Scan(&result.Name, &result.Login, &result.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountPasswordSetupInvitation{}, invalidPasswordSetup()
	}
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

func (s *Service) CompleteMemberPasswordSetup(ctx context.Context, tenantID, token, password string) (MemberSessionCredential, error) {
	if tenantID == "" || !validOpaqueCredential(token, PasswordSetupTokenPrefix) {
		return MemberSessionCredential{}, invalidPasswordSetup()
	}
	if err := validatePassword(password); err != nil {
		return MemberSessionCredential{}, err
	}
	digest := sha256.Sum256([]byte(token))
	var userID uuid.UUID
	var memberID string
	err := s.tx.DB().QueryRowContext(ctx, `SELECT p.user_id,p.member_id `+managedPasswordSetupSQL, digest[:], tenantID).
		Scan(&userID, &memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSessionCredential{}, invalidPasswordSetup()
	}
	if err != nil {
		return MemberSessionCredential{}, err
	}
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	var result MemberSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return hideSetupAuthorityError(err)
		}
		if err := lockPasswordSessionAccount(ctx, tx, tenantID, memberID, userID); err != nil {
			return hideSetupAuthorityError(err)
		}
		if err := lockPasswordRow(ctx, tx, userID); err != nil {
			return err
		}
		var consumed bool
		err := tx.QueryRowContext(ctx, `UPDATE account_setups setup SET consumed_at=statement_timestamp()
			WHERE setup.digest=$1 AND setup.consumed_at IS NULL AND setup.revoked_at IS NULL AND EXISTS (SELECT 1 `+managedPasswordSetupSQL+`) RETURNING true`,
			digest[:], tenantID).Scan(&consumed)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidPasswordSetup()
		}
		if err != nil {
			return err
		}
		if err := replaceAccountPassword(ctx, tx, userID, hash); err != nil {
			return err
		}
		result, err = issueMemberSession(ctx, tx, tenantID, memberID, userID, "password_setup", nil)
		return err
	})
	return result, err
}

func (s *Service) CompleteAccountPasswordSetup(ctx context.Context, token, password string) (AccountSessionCredential, error) {
	if !validOpaqueCredential(token, PasswordSetupTokenPrefix) {
		return AccountSessionCredential{}, invalidPasswordSetup()
	}
	if err := validatePassword(password); err != nil {
		return AccountSessionCredential{}, err
	}
	digest := sha256.Sum256([]byte(token))
	var userID uuid.UUID
	err := s.tx.DB().QueryRowContext(ctx, `SELECT p.user_id `+personalPasswordSetupSQL, digest[:]).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountSessionCredential{}, invalidPasswordSetup()
	}
	if err != nil {
		return AccountSessionCredential{}, err
	}
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return AccountSessionCredential{}, err
	}
	var result AccountSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return hideSetupAuthorityError(err)
		}
		if err := lockPasswordRow(ctx, tx, userID); err != nil {
			return err
		}
		var consumed bool
		err := tx.QueryRowContext(ctx, `UPDATE account_setups setup SET consumed_at=statement_timestamp()
			WHERE setup.digest=$1 AND setup.consumed_at IS NULL AND setup.revoked_at IS NULL AND EXISTS (SELECT 1 `+personalPasswordSetupSQL+`) RETURNING true`,
			digest[:]).Scan(&consumed)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidPasswordSetup()
		}
		if err != nil {
			return err
		}
		if err := replaceAccountPassword(ctx, tx, userID, hash); err != nil {
			return err
		}
		if err := appendAccountPasswordAudit(ctx, tx, userID, "password_reset"); err != nil {
			return err
		}
		result, err = issueAccountSession(ctx, tx, userID, "password_setup")
		return err
	})
	return result, err
}

func lockPasswordRow(ctx context.Context, tx *sql.Tx, userID uuid.UUID) error {
	var id uuid.UUID
	return tx.QueryRowContext(ctx, `SELECT user_id FROM account_passwords WHERE user_id=$1 FOR UPDATE`, userID).Scan(&id)
}

func hideSetupAuthorityError(err error) error {
	if _, public := errs.As(err); public {
		return invalidPasswordSetup()
	}
	return err
}

func appendAccountPasswordAudit(ctx context.Context, tx *sql.Tx, userID uuid.UUID, action string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO account_credential_audit_events (user_id,action)
		VALUES ($1,$2)`, userID, action)
	return err
}
