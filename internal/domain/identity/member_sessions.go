package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/platform/errs"
)

const MemberSessionTokenPrefix = "ones_member_"

type MemberSession struct {
	TenantID        string    `json:"tenantId"`
	MemberID        string    `json:"memberId"`
	Name            string    `json:"name"`
	TenantAdmin     bool      `json:"tenantAdmin"`
	ExpiresAt       time.Time `json:"expiresAt"`
	UserID          string    `json:"-"`
	AuthenticatedAt time.Time `json:"-"`
}

type MemberSessionCredential struct {
	MemberSession
	Token string `json:"-"`
}

func invalidMemberSession() error {
	return errs.Unauthorized("invalid_member_session", "成员会话无效或已过期")
}

func memberIdentityNotBound() error {
	return errs.Forbidden("member_identity_not_bound", "登录身份未绑定目标组织的启用成员")
}

type memberSessionOrigin struct {
	digest          []byte
	authenticatedAt time.Time
	expiresAt       time.Time
}

// The caller locks the directory, member and account before issuing a session.
func issueMemberSession(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID,
	method string, originatingSession *memberSessionOrigin,
) (MemberSessionCredential, error) {
	credential := MemberSessionCredential{Token: newOpaqueCredential(MemberSessionTokenPrefix)}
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
			LEAST(statement_timestamp()+interval '8 hours',$7::timestamptz), $8
		WHERE $7::timestamptz IS NULL OR $7::timestamptz>statement_timestamp()
		RETURNING created_at, authenticated_at, expires_at
	), account_login AS (
		UPDATE users u SET last_login_at = GREATEST(u.last_login_at, created.created_at)
		FROM created WHERE u.id = $4
	), member_login AS (
		UPDATE tenant_members m SET last_login_at = GREATEST(m.last_login_at, created.created_at)
		FROM created WHERE (m.tenant_id,m.id) = ($2,$3)
	)
	SELECT m.tenant_id,m.id,COALESCE(m.name,u.nickname,u.name),m.user_id,
		EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id,a.member_id) = (m.tenant_id,m.id)),
		created.authenticated_at,created.expires_at
	FROM tenant_members m JOIN users u ON u.id=m.user_id CROSS JOIN created
	WHERE (m.tenant_id,m.id,m.user_id)=($2,$3,$4)`,
		digest[:], tenantID, memberID, userID, method, authenticatedAt, originExpiry, originDigest).
		Scan(&credential.TenantID, &credential.MemberID, &credential.Name, &credential.UserID,
			&credential.TenantAdmin, &credential.AuthenticatedAt, &credential.ExpiresAt)
	credential.AuthenticatedAt = credential.AuthenticatedAt.UTC()
	credential.ExpiresAt = credential.ExpiresAt.UTC()
	return credential, err
}

const resolvedMemberSessionSQL = `SELECT m.tenant_id,m.id,COALESCE(m.name,u.nickname,u.name),m.user_id,
	EXISTS (SELECT 1 FROM tenant_admins a WHERE (a.tenant_id,a.member_id) = (m.tenant_id,m.id)),
	s.authenticated_at,s.expires_at
	FROM member_sessions s
	JOIN tenant_members m ON (m.tenant_id,m.id,m.user_id)=(s.tenant_id,s.member_id,s.user_id)
	JOIN users u ON u.id=s.user_id
	WHERE s.digest=$1 AND s.tenant_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
	AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'`

func scanMemberSession(row *sql.Row) (MemberSession, error) {
	var session MemberSession
	err := row.Scan(&session.TenantID, &session.MemberID, &session.Name, &session.UserID,
		&session.TenantAdmin, &session.AuthenticatedAt, &session.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSession{}, invalidMemberSession()
	}
	session.AuthenticatedAt = session.AuthenticatedAt.UTC()
	session.ExpiresAt = session.ExpiresAt.UTC()
	return session, err
}

func (s *Service) ResolveMemberSession(ctx context.Context, tenantID, raw string) (MemberSession, error) {
	if tenantID == "" || !validOpaqueCredential(raw, MemberSessionTokenPrefix) {
		return MemberSession{}, invalidMemberSession()
	}
	digest := sha256.Sum256([]byte(raw))
	return scanMemberSession(s.tx.DB().QueryRowContext(ctx, resolvedMemberSessionSQL, digest[:], tenantID))
}

// RevokeMemberSession does not let another organization logout the session.
func (s *Service) RevokeMemberSession(ctx context.Context, tenantID, raw string) error {
	if tenantID == "" || !validOpaqueCredential(raw, MemberSessionTokenPrefix) {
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

// RequireRecentMemberSession checks the route's authenticated member again after
// the caller takes its directory/account locks.
func RequireRecentMemberSession(ctx context.Context, tx *sql.Tx, tenantID, memberID, raw string) error {
	if !validOpaqueCredential(raw, MemberSessionTokenPrefix) {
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
	if err == nil && !recent {
		return freshAuthenticationRequired()
	}
	return err
}

func freshAuthenticationRequired() error {
	return errs.Forbidden("recent_authentication_required", "需要最近 15 分钟内的密码认证")
}
