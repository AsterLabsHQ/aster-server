package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func invalidMemberSession() error {
	return errs.Unauthorized("invalid_member_session", "成员会话无效或已过期")
}

func memberIdentityNotBound() error {
	return errs.Forbidden("member_identity_not_bound", "登录身份未绑定目标组织的启用成员")
}

// A renewal moves the end of a session eight hours ahead. Seven days after the
// password was checked, the person has to sign in again.
const (
	sessionLifetimeSQL          = `interval '8 hours'`
	emergencySessionLifetimeSQL = `interval '1 hour'`
	sessionRenewLimitSQL        = `interval '7 days'`
	// An organization can choose another limit for its member sessions.
	memberSessionLimitSQL = `COALESCE((SELECT make_interval(hours=>policy.session_hours) FROM tenant_sign_in_policies policy
		WHERE policy.tenant_id=s.tenant_id),interval '7 days')`
	accountContactLoginSQL = `(SELECT c.normalized_value FROM account_contacts c WHERE c.user_id=u.id
		ORDER BY c.kind,c.normalized_value COLLATE "C" LIMIT 1)`
)

type memberSessionOrigin struct {
	digest          []byte
	authenticatedAt time.Time
	expiresAt       time.Time
	connectionID    *uuid.UUID
}

const (
	codePasswordSignInDisabled = "password_sign_in_disabled"
	codeSSORequired            = "sso_required"
)

func ssoRequired() error {
	return errs.Forbidden(codeSSORequired, "组织已强制要求使用单点登录")
}

// requirePasswordSignIn applies the policy of the organization. Enforced SSO
// blocks non-OIDC sign-in for owners too; otherwise owners keep password access.
func requirePasswordSignIn(ctx context.Context, tx *sql.Tx, tenantID, memberID string) error {
	var ssoReq, allowed bool
	err := tx.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT sso_required FROM tenant_sign_in_policies WHERE tenant_id=$1),false),
		COALESCE((SELECT password_enabled FROM tenant_sign_in_policies WHERE tenant_id=$1),true)
		OR EXISTS (SELECT 1 FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2) AND role='owner')`,
		tenantID, memberID).Scan(&ssoReq, &allowed)
	if err != nil {
		return err
	}
	if ssoReq {
		return ssoRequired()
	}
	if !allowed {
		return errs.Forbidden(codePasswordSignInDisabled, "组织已停用密码登录，请使用组织的登录服务")
	}
	return nil
}

// The caller locks the directory, member and account before issuing a session.
func issueMemberSession(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID,
	method string, originatingSession *memberSessionOrigin,
) (identitybiz.MemberSessionCredential, error) {
	credential := identitybiz.MemberSessionCredential{Token: newOpaqueCredential(identitybiz.MemberSessionTokenPrefix)}
	digest := sha256.Sum256([]byte(credential.Token))
	var originDigest []byte
	var connectionID *uuid.UUID
	var authenticatedAt, originExpiry any
	if originatingSession != nil && originatingSession.connectionID != nil {
		connectionID = originatingSession.connectionID
	} else if method == "emergency" {
		if originatingSession != nil {
			originDigest = originatingSession.digest
			authenticatedAt = originatingSession.authenticatedAt
			originExpiry = originatingSession.expiresAt
		}
	} else if err := requirePasswordSignIn(ctx, tx, tenantID, memberID); err != nil {
		return identitybiz.MemberSessionCredential{}, err
	} else if originatingSession != nil {
		originDigest = originatingSession.digest
		authenticatedAt = originatingSession.authenticatedAt
		originExpiry = originatingSession.expiresAt
	}
	err := tx.QueryRowContext(ctx, `WITH s AS (
		SELECT $2::text AS tenant_id, COALESCE($6::timestamptz,statement_timestamp()) AS authenticated_at
	), created AS (
		INSERT INTO member_sessions
			(digest, tenant_id, member_id, user_id, method, authenticated_at, created_at, expires_at, account_session_digest, connection_id)
		SELECT $1, $2, $3, $4, $5, s.authenticated_at, statement_timestamp(),
			CASE WHEN $5='emergency' THEN
				LEAST(statement_timestamp()+`+emergencySessionLifetimeSQL+`,$7::timestamptz,s.authenticated_at+`+memberSessionLimitSQL+`)
			ELSE
				LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,$7::timestamptz,s.authenticated_at+`+memberSessionLimitSQL+`)
			END, $8, $9
		FROM s WHERE ($7::timestamptz IS NULL OR $7::timestamptz>statement_timestamp())
			AND s.authenticated_at+`+memberSessionLimitSQL+`>statement_timestamp()
		RETURNING created_at, authenticated_at, expires_at,
			CASE WHEN method='emergency' THEN expires_at
			ELSE authenticated_at+(SELECT `+memberSessionLimitSQL+` FROM s) END AS renewable_until
	), account_login AS (
		UPDATE users u SET last_login_at = GREATEST(u.last_login_at, created.created_at)
		FROM created WHERE u.id = $4
	), member_login AS (
		UPDATE tenant_members m SET last_login_at = GREATEST(m.last_login_at, created.created_at)
		FROM created WHERE (m.tenant_id,m.id) = ($2,$3)
	)
	SELECT m.tenant_id,m.id,COALESCE(m.name,u.nickname,u.name),
		COALESCE(l.login,`+accountContactLoginSQL+`,''),m.user_id,
		EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id,a.member_id) = (m.tenant_id,m.id)),
		created.authenticated_at,created.expires_at,created.renewable_until
	FROM tenant_members m JOIN users u ON u.id=m.user_id
	LEFT JOIN managed_logins l ON (l.tenant_id,l.user_id)=(m.tenant_id,m.user_id)
	CROSS JOIN created
	WHERE (m.tenant_id,m.id,m.user_id)=($2,$3,$4)`,
		digest[:], tenantID, memberID, userID, method, authenticatedAt, originExpiry, originDigest, connectionID).
		Scan(&credential.TenantID, &credential.MemberID, &credential.Name, &credential.Login, &credential.UserID,
			&credential.TenantAdmin, &credential.AuthenticatedAt, &credential.ExpiresAt, &credential.RenewableUntil)
	credential.AuthenticatedAt = credential.AuthenticatedAt.UTC()
	credential.ExpiresAt = credential.ExpiresAt.UTC()
	credential.RenewableUntil = credential.RenewableUntil.UTC()
	if errors.Is(err, sql.ErrNoRows) {
		return credential, freshAuthenticationRequired()
	}
	return credential, err
}

const resolvedMemberSessionSQL = `SELECT m.tenant_id,m.id,COALESCE(m.name,u.nickname,u.name),
	COALESCE(l.login,` + accountContactLoginSQL + `,''),m.user_id,
	EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id,a.member_id) = (m.tenant_id,m.id)),
	u.managed_by_tenant_id IS NOT DISTINCT FROM m.tenant_id AND EXISTS (SELECT 1 FROM account_passwords p
		WHERE p.user_id=u.id AND p.password_hash IS NOT NULL),
	s.authenticated_at,s.expires_at,
	CASE WHEN s.method='emergency' THEN s.expires_at ELSE s.authenticated_at+` + memberSessionLimitSQL + ` END
	FROM member_sessions s
	JOIN tenant_members m ON (m.tenant_id,m.id,m.user_id)=(s.tenant_id,s.member_id,s.user_id)
	JOIN users u ON u.id=s.user_id
	LEFT JOIN managed_logins l ON (l.tenant_id,l.user_id)=(m.tenant_id,m.user_id)
	WHERE s.digest=$1 AND s.tenant_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
	AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'`

func scanMemberSession(row *sql.Row) (identitybiz.MemberSession, error) {
	var session identitybiz.MemberSession
	err := row.Scan(&session.TenantID, &session.MemberID, &session.Name, &session.Login, &session.UserID,
		&session.TenantAdmin, &session.CanChangePassword, &session.AuthenticatedAt, &session.ExpiresAt, &session.RenewableUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.MemberSession{}, invalidMemberSession()
	}
	session.AuthenticatedAt = session.AuthenticatedAt.UTC()
	session.ExpiresAt = session.ExpiresAt.UTC()
	session.RenewableUntil = session.RenewableUntil.UTC()
	return session, err
}

func (s *Service) ResolveMemberSession(ctx context.Context, tenantID, raw string) (identitybiz.MemberSession, error) {
	if tenantID == "" || !validOpaqueCredential(raw, identitybiz.MemberSessionTokenPrefix) {
		return identitybiz.MemberSession{}, invalidMemberSession()
	}
	digest := sha256.Sum256([]byte(raw))
	return scanMemberSession(s.tx.DB().QueryRowContext(ctx, resolvedMemberSessionSQL, digest[:], tenantID))
}

// RenewMemberSession keeps an active session open. The token stays the same, so
// that several tabs can renew at once and keep their CSRF proof. The account
// session that issued the member session is renewed with it.
func (s *Service) RenewMemberSession(ctx context.Context, tenantID, raw string) (identitybiz.MemberSession, error) {
	if tenantID == "" || !validOpaqueCredential(raw, identitybiz.MemberSessionTokenPrefix) {
		return identitybiz.MemberSession{}, invalidMemberSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var session identitybiz.MemberSession
	var ended error
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// The account session comes first, as in a sign-out. Emergency sessions
		// expire after one hour without renewal.
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions a SET expires_at=GREATEST(a.expires_at,
				LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,a.authenticated_at+`+sessionRenewLimitSQL+`))
			FROM member_sessions s WHERE s.digest=$1 AND s.tenant_id=$2 AND s.method<>'emergency' AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
			AND a.digest=s.account_session_digest AND a.revoked_at IS NULL AND a.expires_at>statement_timestamp()`,
			digest[:], tenantID); err != nil {
			return err
		}
		// The organization can have shortened its limit since the last renewal.
		if _, err := tx.ExecContext(ctx, `UPDATE member_sessions s SET
				revoked_at=CASE WHEN s.authenticated_at+`+memberSessionLimitSQL+`<=statement_timestamp() THEN statement_timestamp() END,
				expires_at=CASE WHEN s.authenticated_at+`+memberSessionLimitSQL+`<=statement_timestamp() THEN s.expires_at
					ELSE LEAST(s.authenticated_at+`+memberSessionLimitSQL+`,GREATEST(s.expires_at,LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,
						(SELECT a.expires_at FROM account_sessions a WHERE a.digest=s.account_session_digest)))) END
			WHERE s.digest=$1 AND s.tenant_id=$2 AND s.method<>'emergency' AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()`,
			digest[:], tenantID); err != nil {
			return err
		}
		session, ended = scanMemberSession(tx.QueryRowContext(ctx, resolvedMemberSessionSQL, digest[:], tenantID))
		if _, ok := errs.As(ended); ok {
			return nil // keep the end of the session
		}
		return ended
	})
	if err == nil {
		err = ended
	}
	if err != nil {
		return identitybiz.MemberSession{}, err
	}
	return session, nil
}

// RevokeMemberSession does not let another organization logout the session.
func (s *Service) RevokeMemberSession(ctx context.Context, tenantID, raw string) error {
	if tenantID == "" || !validOpaqueCredential(raw, identitybiz.MemberSessionTokenPrefix) {
		return invalidMemberSession()
	}
	digest := sha256.Sum256([]byte(raw))
	result, err := s.tx.DB().ExecContext(ctx, `UPDATE member_sessions SET revoked_at=COALESCE(revoked_at,clock_timestamp())
		WHERE digest=$1 AND tenant_id=$2`, digest[:], tenantID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return invalidMemberSession()
	}
	return err
}

// ActiveMemberSessions lists where the caller is signed in to this organization.
func (s *Service) ActiveMemberSessions(ctx context.Context, actor authz.Subject, token string) ([]identitybiz.ActiveMemberSession, error) {
	if actor.Kind() != authz.Member {
		return nil, applicationOperationForbidden()
	}
	digest := sha256.Sum256([]byte(token))
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT id::text,method,authenticated_at,expires_at,digest=$3
		FROM member_sessions WHERE (tenant_id,member_id)=($1,$2) AND revoked_at IS NULL AND expires_at>statement_timestamp()
		ORDER BY digest=$3 DESC,authenticated_at DESC,id LIMIT 100`, actor.TenantID(), actor.MemberID(), digest[:])
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.ActiveMemberSession, error) {
		var session identitybiz.ActiveMemberSession
		err := row.Scan(&session.ID, &session.Method, &session.SignedInAt, &session.ExpiresAt, &session.Current)
		session.SignedInAt, session.ExpiresAt = session.SignedInAt.UTC(), session.ExpiresAt.UTC()
		return session, err
	})
}

// EndMemberSession signs the caller out in one other place.
func (s *Service) EndMemberSession(ctx context.Context, actor authz.Subject, token, sessionID string) error {
	id, err := uuid.Parse(sessionID)
	if err != nil {
		return memberSessionNotFound()
	}
	return s.endOtherSessions(ctx, actor, token, &id)
}

// EndOtherMemberSessions signs the caller out everywhere except here.
func (s *Service) EndOtherMemberSessions(ctx context.Context, actor authz.Subject, token string) error {
	return s.endOtherSessions(ctx, actor, token, nil)
}

func memberSessionNotFound() error {
	return errs.Concealed("member_session_not_found", "会话不存在或已失效")
}

// endOtherSessions also ends the account sessions that opened the ended member
// sessions. Otherwise the same browser could return without a password.
func (s *Service) endOtherSessions(ctx context.Context, actor authz.Subject, token string, id *uuid.UUID) error {
	if actor.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	session, err := s.ResolveMemberSession(ctx, actor.TenantID(), token)
	if err != nil {
		return err
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(token))
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if err := lockPasswordSessionAccount(ctx, tx, actor.TenantID(), actor.MemberID(), userID); err != nil {
			return err
		}
		if err := requireMemberSession(ctx, tx, actor.TenantID(), actor.MemberID(), token, false); err != nil {
			return err
		}
		if id != nil {
			var current bool
			err := tx.QueryRowContext(ctx, `SELECT digest=$4 FROM member_sessions
				WHERE (tenant_id,member_id,id)=($1,$2,$3) AND revoked_at IS NULL AND expires_at>statement_timestamp()`,
				actor.TenantID(), actor.MemberID(), *id, digest[:]).Scan(&current)
			if errors.Is(err, sql.ErrNoRows) {
				return memberSessionNotFound()
			}
			if err != nil {
				return err
			}
			if current {
				return conflict("current_member_session", "当前会话请使用退出登录")
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions a SET revoked_at=GREATEST(clock_timestamp(),a.authenticated_at)
			FROM member_sessions s WHERE (s.tenant_id,s.member_id)=($1,$2) AND ($3::uuid IS NULL OR s.id=$3)
			AND s.revoked_at IS NULL AND a.digest=s.account_session_digest AND a.revoked_at IS NULL
			AND a.digest IS DISTINCT FROM (SELECT c.account_session_digest FROM member_sessions c WHERE c.digest=$4)`,
			actor.TenantID(), actor.MemberID(), id, digest[:]); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE member_sessions s SET revoked_at=GREATEST(clock_timestamp(),s.created_at)
			WHERE s.user_id=$5 AND s.digest<>$4 AND s.revoked_at IS NULL
			AND ((s.tenant_id,s.member_id)=($1,$2) AND ($3::uuid IS NULL OR s.id=$3)
				OR EXISTS (SELECT 1 FROM account_sessions a WHERE a.digest=s.account_session_digest AND a.revoked_at IS NOT NULL))`,
			actor.TenantID(), actor.MemberID(), id, digest[:], userID)
		return err
	})
}

// requireMemberSession checks the route's authenticated member again under a
// share lock on the session row, optionally enforcing the recent sign-in window.
func requireMemberSession(ctx context.Context, tx *sql.Tx, tenantID, memberID, raw string, recentOnly bool) error {
	if !validOpaqueCredential(raw, identitybiz.MemberSessionTokenPrefix) {
		return invalidMemberSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var recent bool
	err := tx.QueryRowContext(ctx, `SELECT session.authenticated_at > statement_timestamp()-interval '15 minutes'
		FROM member_sessions session
		JOIN tenant_members member
			ON (member.tenant_id,member.id,member.user_id)=(session.tenant_id,session.member_id,session.user_id)
		JOIN users account ON account.id=session.user_id
		WHERE session.digest=$1 AND (session.tenant_id,session.member_id)=($2,$3)
		AND session.revoked_at IS NULL AND session.expires_at>statement_timestamp()
		AND member.disabled_at IS NULL AND member.left_at IS NULL AND account.status='active'
		FOR SHARE OF session`, digest[:], tenantID, memberID).Scan(&recent)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidMemberSession()
	}
	if err == nil && recentOnly && !recent {
		return freshAuthenticationRequired()
	}
	return err
}

// RequireRecentMemberSession checks the route's authenticated member again after
// the caller takes its directory/account locks.
func RequireRecentMemberSession(ctx context.Context, tx *sql.Tx, tenantID, memberID, raw string) error {
	return requireMemberSession(ctx, tx, tenantID, memberID, raw, true)
}

func freshAuthenticationRequired() error {
	return errs.Forbidden("recent_authentication_required", "需要在最近 15 分钟内登录过")
}
