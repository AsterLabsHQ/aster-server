package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

const AccountSessionTokenPrefix = "ones_account_"

func digestAccountSession(raw string) []byte {
	digest := sha256.Sum256([]byte(raw))
	return digest[:]
}

type AccountSession struct {
	method          string
	UserID          string    `json:"userId"`
	Name            string    `json:"name"`
	ExpiresAt       time.Time `json:"expiresAt"`
	AuthenticatedAt time.Time `json:"-"`
}

type AccountSessionCredential struct {
	AccountSession
	Token string `json:"-"`
}

type AccountOrganization struct {
	TenantID string `json:"-"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
}

func invalidAccountSession() error {
	return errs.Unauthorized("invalid_account_session", "账号会话无效或已过期")
}

func issueAccountSession(ctx context.Context, tx *sql.Tx, userID uuid.UUID, method string) (AccountSessionCredential, error) {
	result := AccountSessionCredential{Token: newOpaqueCredential(AccountSessionTokenPrefix)}
	digest := sha256.Sum256([]byte(result.Token))
	err := tx.QueryRowContext(ctx, `WITH created AS (
		INSERT INTO account_sessions (digest,user_id,method,authenticated_at,expires_at)
		SELECT $1,id,$3,statement_timestamp(),statement_timestamp()+interval '8 hours'
		FROM users WHERE id=$2 AND status='active' AND managed_by_tenant_id IS NULL
		RETURNING user_id,authenticated_at,expires_at
	), account_login AS (
		UPDATE users u SET last_login_at=GREATEST(u.last_login_at,created.authenticated_at)
		FROM created WHERE u.id=created.user_id
	)
	SELECT u.id,COALESCE(u.nickname,u.name),created.authenticated_at,created.expires_at,$3::text
	FROM created JOIN users u ON u.id=created.user_id`, digest[:], userID, method).
		Scan(&result.UserID, &result.Name, &result.AuthenticatedAt, &result.ExpiresAt, &result.method)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountSessionCredential{}, invalidAccountSession()
	}
	result.AuthenticatedAt = result.AuthenticatedAt.UTC()
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

const resolvedAccountSessionSQL = `SELECT u.id,COALESCE(u.nickname,u.name),s.authenticated_at,s.expires_at,s.method
	FROM account_sessions s JOIN users u ON u.id=s.user_id
	WHERE s.digest=$1 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
	AND u.status='active' AND u.managed_by_tenant_id IS NULL`

func scanAccountSession(row *sql.Row) (AccountSession, error) {
	var result AccountSession
	err := row.Scan(&result.UserID, &result.Name, &result.AuthenticatedAt, &result.ExpiresAt, &result.method)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountSession{}, invalidAccountSession()
	}
	result.AuthenticatedAt = result.AuthenticatedAt.UTC()
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

func (s *Service) ResolveAccountSession(ctx context.Context, raw string) (AccountSession, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return AccountSession{}, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	return scanAccountSession(s.tx.DB().QueryRowContext(ctx, resolvedAccountSessionSQL, digest[:]))
}

func (s *Service) RevokeAccountSession(ctx context.Context, raw string) error {
	session, err := s.ResolveAccountSession(ctx, raw)
	if err != nil {
		return err
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(raw))
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET revoked_at=clock_timestamp()
			WHERE digest=$1 AND user_id=$2 AND revoked_at IS NULL`, digest[:], userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at=clock_timestamp()
			WHERE account_session_digest=$1 AND revoked_at IS NULL`, digest[:])
		return err
	})
}

func (s *Service) AccountOrganizations(ctx context.Context, raw string) ([]AccountOrganization, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return nil, invalidAccountSession()
	}
	var result []AccountOrganization
	digest := sha256.Sum256([]byte(raw))
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		session, err := scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL, digest[:]))
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.id,t.slug,t.name FROM tenants t
			JOIN tenant_members m ON m.tenant_id=t.id
			WHERE m.user_id=$1 AND m.disabled_at IS NULL AND m.left_at IS NULL ORDER BY t.slug COLLATE "C"`, session.UserID)
		if err != nil {
			return err
		}
		result, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (AccountOrganization, error) {
			var org AccountOrganization
			err := row.Scan(&org.TenantID, &org.Slug, &org.Name)
			return org, err
		})
		return err
	})
	return result, err
}

// RequirePlatformAdminSessionTx establishes platform authority from an account
// credential inside the transaction making the platform mutation.
func (s *Service) RequirePlatformAdminSessionTx(ctx context.Context, tx *sql.Tx, raw string) (uuid.UUID, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return uuid.Nil, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var userID uuid.UUID
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM account_sessions WHERE digest=$1`, digest[:]).Scan(&userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, invalidAccountSession()
		}
		return uuid.Nil, err
	}
	if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
		return uuid.Nil, invalidAccountSession()
	}
	if _, err := scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL+` FOR SHARE OF s`, digest[:])); err != nil {
		return uuid.Nil, err
	}
	var grantedID uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM platform_admins WHERE user_id=$1 FOR SHARE`, userID).Scan(&grantedID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, errs.Forbidden("platform_admin_required", "需要平台管理员权限")
	}
	return grantedID, err
}
