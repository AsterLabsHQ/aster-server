package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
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
	sessionLifetimeSQL     = `interval '8 hours'`
	sessionRenewLimitSQL   = `interval '7 days'`
	accountContactLoginSQL = `(SELECT c.normalized_value FROM account_contacts c WHERE c.user_id=u.id
		ORDER BY c.kind,c.normalized_value COLLATE "C" LIMIT 1)`
)

type memberSessionOrigin struct {
	digest          []byte
	authenticatedAt time.Time
	expiresAt       time.Time
}

// The caller locks the directory, member and account before issuing a session.
func issueMemberSession(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID,
	method string, originatingSession *memberSessionOrigin,
) (identitybiz.MemberSessionCredential, error) {
	credential := identitybiz.MemberSessionCredential{Token: newOpaqueCredential(identitybiz.MemberSessionTokenPrefix)}
	digest := sha256.Sum256([]byte(credential.Token))
	var originDigest []byte
	var authenticatedAt, originExpiry any
	if originatingSession != nil {
		originDigest = originatingSession.digest
		authenticatedAt = originatingSession.authenticatedAt
		originExpiry = originatingSession.expiresAt
	}
	err := tx.QueryRowContext(ctx, `WITH created AS (
		INSERT INTO member_sessions
			(digest, tenant_id, member_id, user_id, method, authenticated_at, created_at, expires_at, account_session_digest)
		SELECT $1, $2, $3, $4, $5, COALESCE($6,statement_timestamp()), statement_timestamp(),
			LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,$7::timestamptz), $8
		WHERE $7::timestamptz IS NULL OR $7::timestamptz>statement_timestamp()
		RETURNING created_at, authenticated_at, expires_at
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
		created.authenticated_at,created.expires_at,created.authenticated_at+`+sessionRenewLimitSQL+`
	FROM tenant_members m JOIN users u ON u.id=m.user_id
	LEFT JOIN managed_logins l ON (l.tenant_id,l.user_id)=(m.tenant_id,m.user_id)
	CROSS JOIN created
	WHERE (m.tenant_id,m.id,m.user_id)=($2,$3,$4)`,
		digest[:], tenantID, memberID, userID, method, authenticatedAt, originExpiry, originDigest).
		Scan(&credential.TenantID, &credential.MemberID, &credential.Name, &credential.Login, &credential.UserID,
			&credential.TenantAdmin, &credential.AuthenticatedAt, &credential.ExpiresAt, &credential.RenewableUntil)
	credential.AuthenticatedAt = credential.AuthenticatedAt.UTC()
	credential.ExpiresAt = credential.ExpiresAt.UTC()
	credential.RenewableUntil = credential.RenewableUntil.UTC()
	return credential, err
}

const resolvedMemberSessionSQL = `SELECT m.tenant_id,m.id,COALESCE(m.name,u.nickname,u.name),
	COALESCE(l.login,` + accountContactLoginSQL + `,''),m.user_id,
	EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id,a.member_id) = (m.tenant_id,m.id)),
	s.authenticated_at,s.expires_at,s.authenticated_at+` + sessionRenewLimitSQL + `
	FROM member_sessions s
	JOIN tenant_members m ON (m.tenant_id,m.id,m.user_id)=(s.tenant_id,s.member_id,s.user_id)
	JOIN users u ON u.id=s.user_id
	LEFT JOIN managed_logins l ON (l.tenant_id,l.user_id)=(m.tenant_id,m.user_id)
	WHERE s.digest=$1 AND s.tenant_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
	AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'`

func scanMemberSession(row *sql.Row) (identitybiz.MemberSession, error) {
	var session identitybiz.MemberSession
	err := row.Scan(&session.TenantID, &session.MemberID, &session.Name, &session.Login, &session.UserID,
		&session.TenantAdmin, &session.AuthenticatedAt, &session.ExpiresAt, &session.RenewableUntil)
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
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// The account session comes first, as in a sign-out. Each statement checks
		// a session again after it waited for a revocation.
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions a SET expires_at=GREATEST(a.expires_at,
				LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,a.authenticated_at+`+sessionRenewLimitSQL+`))
			FROM member_sessions s WHERE s.digest=$1 AND s.tenant_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
			AND a.digest=s.account_session_digest AND a.revoked_at IS NULL AND a.expires_at>statement_timestamp()`,
			digest[:], tenantID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE member_sessions s SET expires_at=GREATEST(s.expires_at,
				LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,s.authenticated_at+`+sessionRenewLimitSQL+`,
					(SELECT a.expires_at FROM account_sessions a WHERE a.digest=s.account_session_digest)))
			WHERE s.digest=$1 AND s.tenant_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()`,
			digest[:], tenantID); err != nil {
			return err
		}
		var err error
		session, err = scanMemberSession(tx.QueryRowContext(ctx, resolvedMemberSessionSQL, digest[:], tenantID))
		return err
	})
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
	return errs.Forbidden("recent_authentication_required", "需要最近 15 分钟内的密码认证")
}
