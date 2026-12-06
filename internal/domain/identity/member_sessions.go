package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

const MemberSessionTokenPrefix = "ones_member_"

type MemberSession struct {
	TenantID    string    `json:"tenantId"`
	MemberID    string    `json:"memberId"`
	Name        string    `json:"name"`
	TenantAdmin bool      `json:"tenantAdmin"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type MemberSessionCredential struct {
	MemberSession
	Token string `json:"-"`
}

type MemberSessionProvider struct {
	ClientID  string
	SessionID string
}

func invalidMemberSession() error {
	return errs.Unauthorized("invalid_member_session", "成员会话无效或已过期")
}

func memberIdentityNotBound() error {
	return errs.Forbidden("member_identity_not_bound", "该登录身份未绑定目标租户的启用成员")
}

// CreateMemberSession takes the exact claims already verified by the OIDC callback.
func (s *Service) CreateMemberSession(ctx context.Context, tenantID, issuer, subject string, provider MemberSessionProvider) (MemberSessionCredential, error) {
	if tenantID == "" || validateMemberOIDCIdentity(issuer, subject) != nil {
		return MemberSessionCredential{}, memberIdentityNotBound()
	}
	if provider.SessionID == "" {
		db := s.tx.DB()
		if db == nil {
			return MemberSessionCredential{}, platformdb.ErrNilDB
		}
		return issueMemberOIDCSession(ctx, db, tenantID, issuer, subject, nil, nil)
	}
	scope, ok := memberProviderSessionScope(issuer, provider)
	if !ok {
		return MemberSessionCredential{}, invalidMemberLogin()
	}
	var credential MemberSessionCredential
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockMemberProviderSession(ctx, tx, scope); err != nil {
			return err
		}
		// Use a fresh statement after acquiring the lock to observe a concurrent logout commit.
		var revoked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM member_oidc_session_revocations
			WHERE provider_session_scope = $1 AND subject IN ('', $2))`, scope[:], subject).Scan(&revoked); err != nil {
			return err
		}
		if revoked {
			return invalidMemberLogin()
		}
		var err error
		credential, err = issueMemberOIDCSession(ctx, tx, tenantID, issuer, subject, provider.ClientID, scope[:])
		return err
	})
	if err != nil {
		return MemberSessionCredential{}, err
	}
	return credential, nil
}

type memberSessionQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func issueMemberOIDCSession(ctx context.Context, queries memberSessionQueryer, tenantID, issuer, subject string, clientID any, providerScope []byte) (MemberSessionCredential, error) {
	credential := MemberSessionCredential{Token: newOpaqueCredential(MemberSessionTokenPrefix)}
	digest := sha256.Sum256([]byte(credential.Token))
	// Lock the member, account and binding in that order before issuing a session.
	err := queries.QueryRowContext(ctx, `WITH member AS MATERIALIZED (
		SELECT m.tenant_id, m.id, m.user_id, m.name FROM member_oidc_identities identity
		JOIN tenant_members m ON m.user_id = identity.user_id
		WHERE identity.issuer = $2 AND identity.subject = $3 AND m.tenant_id = $1 AND m.disabled_at IS NULL
		FOR NO KEY UPDATE OF m
	), account AS MATERIALIZED (
		SELECT u.id, u.name, u.nickname FROM member JOIN users u ON u.id = member.user_id
		WHERE u.status = 'active' FOR NO KEY UPDATE OF u
	), binding AS MATERIALIZED (
		SELECT identity.issuer, identity.subject FROM account
		JOIN member_oidc_identities identity ON identity.user_id = account.id
		WHERE identity.issuer = $2 AND identity.subject = $3 AND identity.revoked_at IS NULL
		FOR NO KEY UPDATE OF identity
	), created AS (
		INSERT INTO member_sessions (digest, tenant_id, member_id, issuer, subject, provider_client_id, provider_session_scope, expires_at)
		SELECT $4, member.tenant_id, member.id, binding.issuer, binding.subject, $5, $6, clock_timestamp() + interval '8 hours'
		FROM member CROSS JOIN binding
		RETURNING created_at, expires_at
	), account_login AS (
		UPDATE users u SET last_login_at = GREATEST(u.last_login_at, created.created_at)
		FROM account, created WHERE u.id = account.id
	), member_login AS (
		UPDATE tenant_members m SET last_login_at = GREATEST(m.last_login_at, created.created_at)
		FROM member, created WHERE (m.tenant_id, m.id) = (member.tenant_id, member.id)
	), binding_login AS (
		UPDATE member_oidc_identities identity SET last_used_at = GREATEST(identity.last_used_at, created.created_at)
		FROM binding, created WHERE (identity.issuer, identity.subject) = (binding.issuer, binding.subject)
	)
	SELECT member.tenant_id, member.id, COALESCE(member.name, account.nickname, account.name),
		EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id, a.member_id) = (member.tenant_id, member.id)), created.expires_at
	FROM member CROSS JOIN account CROSS JOIN created`,
		tenantID, issuer, subject, digest[:], clientID, providerScope).Scan(&credential.TenantID, &credential.MemberID, &credential.Name, &credential.TenantAdmin, &credential.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSessionCredential{}, memberIdentityNotBound()
	}
	if err != nil {
		return MemberSessionCredential{}, err
	}
	credential.ExpiresAt = credential.ExpiresAt.UTC()
	return credential, nil
}

// issuePasswordSession signs in a person who proved their identity with the account password,
// so the session carries no OIDC binding.
func issuePasswordSession(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (MemberSessionCredential, error) {
	credential := MemberSessionCredential{Token: newOpaqueCredential(MemberSessionTokenPrefix)}
	digest := sha256.Sum256([]byte(credential.Token))
	err := tx.QueryRowContext(ctx, `WITH member AS MATERIALIZED (
		SELECT m.tenant_id, m.id, m.user_id, m.name FROM tenant_members m
		WHERE (m.tenant_id, m.id) = ($1, $2) AND m.disabled_at IS NULL FOR NO KEY UPDATE OF m
	), account AS MATERIALIZED (
		SELECT u.id, u.name, u.nickname FROM member JOIN users u ON u.id = member.user_id
		WHERE u.status = 'active' FOR NO KEY UPDATE OF u
	), created AS (
		INSERT INTO member_sessions (digest, tenant_id, member_id, expires_at)
		SELECT $3, member.tenant_id, member.id, clock_timestamp() + interval '8 hours' FROM member CROSS JOIN account
		RETURNING created_at, expires_at
	), account_login AS (
		UPDATE users u SET last_login_at = GREATEST(u.last_login_at, created.created_at)
		FROM account, created WHERE u.id = account.id
	), member_login AS (
		UPDATE tenant_members m SET last_login_at = GREATEST(m.last_login_at, created.created_at)
		FROM member, created WHERE (m.tenant_id, m.id) = (member.tenant_id, member.id)
	)
	SELECT member.tenant_id, member.id, COALESCE(member.name, account.nickname, account.name),
		EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id, a.member_id) = (member.tenant_id, member.id)), created.expires_at
	FROM member CROSS JOIN account CROSS JOIN created`, tenantID, memberID, digest[:]).
		Scan(&credential.TenantID, &credential.MemberID, &credential.Name, &credential.TenantAdmin, &credential.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSessionCredential{}, memberIdentityNotBound()
	}
	credential.ExpiresAt = credential.ExpiresAt.UTC()
	return credential, err
}

func (s *Service) ResolveMemberSession(ctx context.Context, raw string) (MemberSession, error) {
	if !validOpaqueCredential(raw, MemberSessionTokenPrefix) {
		return MemberSession{}, invalidMemberSession()
	}
	digest := sha256.Sum256([]byte(raw))
	db := s.tx.DB()
	if db == nil {
		return MemberSession{}, platformdb.ErrNilDB
	}
	var session MemberSession
	// A session opened through OIDC lives only as long as the binding it was opened with.
	err := db.QueryRowContext(ctx, `SELECT s.tenant_id, s.member_id, COALESCE(m.name, u.nickname, u.name),
		EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id, a.member_id) = (m.tenant_id, m.id)), s.expires_at FROM member_sessions s
		JOIN tenant_members m ON (m.tenant_id, m.id) = (s.tenant_id, s.member_id)
		JOIN users u ON u.id = m.user_id
		LEFT JOIN member_oidc_identities identity ON (identity.issuer, identity.subject, identity.user_id) = (s.issuer, s.subject, m.user_id)
		WHERE s.digest = $1 AND s.revoked_at IS NULL AND s.expires_at > statement_timestamp()
		AND m.disabled_at IS NULL AND u.status = 'active'
		AND (s.issuer IS NULL OR (identity.user_id IS NOT NULL AND identity.revoked_at IS NULL))`, digest[:]).Scan(&session.TenantID, &session.MemberID, &session.Name, &session.TenantAdmin, &session.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSession{}, invalidMemberSession()
	}
	if err != nil {
		return MemberSession{}, err
	}
	session.ExpiresAt = session.ExpiresAt.UTC()
	return session, nil
}

func (s *Service) RevokeMemberSession(ctx context.Context, raw string) error {
	if !validOpaqueCredential(raw, MemberSessionTokenPrefix) {
		return nil
	}
	digest := sha256.Sum256([]byte(raw))
	db := s.tx.DB()
	if db == nil {
		return platformdb.ErrNilDB
	}
	_, err := db.ExecContext(ctx, `UPDATE member_sessions SET revoked_at = clock_timestamp()
		WHERE digest = $1 AND revoked_at IS NULL`, digest[:])
	return err
}
