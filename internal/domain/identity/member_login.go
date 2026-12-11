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

const (
	memberLoginStatePrefix   = "ones_lstate_"
	memberLoginBrowserPrefix = "ones_lbrowser_"
)

type MemberLoginAttempt struct {
	State        string    `json:"-"`
	BrowserToken string    `json:"-"`
	Nonce        string    `json:"-"`
	PKCEVerifier string    `json:"-"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

type MemberLoginChallenge struct {
	TenantID     string `json:"tenantId"`
	Issuer       string `json:"issuer"`
	Nonce        string `json:"-"`
	PKCEVerifier string `json:"-"`
}

func invalidMemberLogin() error {
	return errs.Unauthorized("invalid_member_login", "登录请求无效或已过期")
}

func (s *Service) StartMemberLogin(ctx context.Context, tenantID, issuer string) (MemberLoginAttempt, error) {
	if tenantID == "" || !validMemberOIDCIssuer(issuer) {
		return MemberLoginAttempt{}, invalidMemberLogin()
	}
	db := s.tx.DB()
	if db == nil {
		return MemberLoginAttempt{}, platformdb.ErrNilDB
	}
	attempt := MemberLoginAttempt{
		State: newOpaqueCredential(memberLoginStatePrefix), BrowserToken: newOpaqueCredential(memberLoginBrowserPrefix),
		Nonce: newOpaqueCredential(""), PKCEVerifier: newOpaqueCredential(""),
	}
	stateDigest := sha256.Sum256([]byte(attempt.State))
	browserDigest := sha256.Sum256([]byte(attempt.BrowserToken))
	err := db.QueryRowContext(ctx, `WITH expired_attempts AS (
		SELECT state_digest FROM member_login_attempts WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 100 FOR UPDATE SKIP LOCKED
	), clean_attempts AS (
		DELETE FROM member_login_attempts USING expired_attempts
		WHERE member_login_attempts.state_digest = expired_attempts.state_digest
	)
	INSERT INTO member_login_attempts (state_digest, browser_digest, tenant_id, issuer, nonce, pkce_verifier, expires_at)
	SELECT $1, $2, tenant.id, $4, $5, $6, statement_timestamp() + interval '10 minutes'
	FROM tenants tenant WHERE tenant.id = $3 RETURNING expires_at`, stateDigest[:], browserDigest[:], tenantID,
		issuer, attempt.Nonce, attempt.PKCEVerifier).Scan(&attempt.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberLoginAttempt{}, invalidMemberLogin()
	}
	if err != nil {
		return MemberLoginAttempt{}, err
	}
	attempt.ExpiresAt = attempt.ExpiresAt.UTC()
	return attempt, nil
}

// CleanupExpiredMemberSessions runs independently of OIDC and password logins.
func (s *Service) CleanupExpiredMemberSessions(ctx context.Context) (int64, error) {
	db := s.tx.DB()
	if db == nil {
		return 0, platformdb.ErrNilDB
	}
	result, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT digest FROM member_sessions WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at, digest LIMIT 500 FOR UPDATE SKIP LOCKED
	)
	DELETE FROM member_sessions USING expired WHERE member_sessions.digest = expired.digest`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *Service) ConsumeMemberLogin(ctx context.Context, state, browser string) (MemberLoginChallenge, error) {
	if !validOpaqueCredential(state, memberLoginStatePrefix) || !validOpaqueCredential(browser, memberLoginBrowserPrefix) {
		return MemberLoginChallenge{}, invalidMemberLogin()
	}
	stateDigest := sha256.Sum256([]byte(state))
	browserDigest := sha256.Sum256([]byte(browser))
	db := s.tx.DB()
	if db == nil {
		return MemberLoginChallenge{}, platformdb.ErrNilDB
	}
	var challenge MemberLoginChallenge
	err := db.QueryRowContext(ctx, `DELETE FROM member_login_attempts WHERE state_digest = $1 AND browser_digest = $2
		AND expires_at > statement_timestamp() RETURNING tenant_id, issuer, nonce, pkce_verifier`, stateDigest[:], browserDigest[:]).
		Scan(&challenge.TenantID, &challenge.Issuer, &challenge.Nonce, &challenge.PKCEVerifier)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberLoginChallenge{}, invalidMemberLogin()
	}
	return challenge, err
}
