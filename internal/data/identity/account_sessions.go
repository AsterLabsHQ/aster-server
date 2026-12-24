package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const AccountSessionTokenPrefix = "ones_account_"

func digestAccountSession(raw string) []byte {
	digest := sha256.Sum256([]byte(raw))
	return digest[:]
}

func invalidAccountSession() error {
	return errs.Unauthorized("invalid_account_session", "账号会话无效或已过期")
}

func issueAccountSession(ctx context.Context, tx *sql.Tx, userID uuid.UUID, method string) (identitybiz.AccountSessionCredential, error) {
	result := identitybiz.AccountSessionCredential{Token: newOpaqueCredential(AccountSessionTokenPrefix)}
	digest := sha256.Sum256([]byte(result.Token))
	err := tx.QueryRowContext(ctx, `WITH created AS (
		INSERT INTO account_sessions (digest,user_id,method,authenticated_at,expires_at)
		SELECT $1,id,$3,statement_timestamp(),statement_timestamp()+`+sessionLifetimeSQL+`
		FROM users WHERE id=$2 AND status='active' AND managed_by_tenant_id IS NULL
		RETURNING user_id,authenticated_at,expires_at
	), account_login AS (
		UPDATE users u SET last_login_at=GREATEST(u.last_login_at,created.authenticated_at)
		FROM created WHERE u.id=created.user_id
	)
	SELECT u.id,COALESCE(u.nickname,u.name),COALESCE(`+accountContactLoginSQL+`,''),
		created.authenticated_at,created.expires_at,
		created.authenticated_at+`+sessionRenewLimitSQL+`,$3::text
	FROM created JOIN users u ON u.id=created.user_id`, digest[:], userID, method).
		Scan(&result.UserID, &result.Name, &result.Login, &result.AuthenticatedAt, &result.ExpiresAt, &result.RenewableUntil, &result.Method)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.AccountSessionCredential{}, invalidAccountSession()
	}
	result.AuthenticatedAt = result.AuthenticatedAt.UTC()
	result.ExpiresAt = result.ExpiresAt.UTC()
	result.RenewableUntil = result.RenewableUntil.UTC()
	return result, err
}

const resolvedAccountSessionSQL = `SELECT u.id,COALESCE(u.nickname,u.name),
	COALESCE(` + accountContactLoginSQL + `,''),s.authenticated_at,s.expires_at,
	s.authenticated_at+` + sessionRenewLimitSQL + `,s.method
	FROM account_sessions s JOIN users u ON u.id=s.user_id
	WHERE s.digest=$1 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
	AND u.status='active' AND u.managed_by_tenant_id IS NULL`

func scanAccountSession(row *sql.Row) (identitybiz.AccountSession, error) {
	var result identitybiz.AccountSession
	err := row.Scan(&result.UserID, &result.Name, &result.Login, &result.AuthenticatedAt, &result.ExpiresAt, &result.RenewableUntil, &result.Method)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.AccountSession{}, invalidAccountSession()
	}
	result.AuthenticatedAt = result.AuthenticatedAt.UTC()
	result.ExpiresAt = result.ExpiresAt.UTC()
	result.RenewableUntil = result.RenewableUntil.UTC()
	return result, err
}

func (s *Service) ResolveAccountSession(ctx context.Context, raw string) (identitybiz.AccountSession, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return identitybiz.AccountSession{}, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	return scanAccountSession(s.tx.DB().QueryRowContext(ctx, resolvedAccountSessionSQL, digest[:]))
}

// RenewAccountSession keeps an active account session open under the same token.
func (s *Service) RenewAccountSession(ctx context.Context, raw string) (identitybiz.AccountSession, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return identitybiz.AccountSession{}, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var session identitybiz.AccountSession
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET expires_at=GREATEST(expires_at,
				LEAST(statement_timestamp()+`+sessionLifetimeSQL+`,authenticated_at+`+sessionRenewLimitSQL+`))
			WHERE digest=$1 AND revoked_at IS NULL AND expires_at>statement_timestamp()`, digest[:]); err != nil {
			return err
		}
		var err error
		session, err = scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL, digest[:]))
		return err
	})
	if err != nil {
		return identitybiz.AccountSession{}, err
	}
	return session, nil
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

func (s *Service) AccountOrganizations(ctx context.Context, raw string) ([]identitybiz.AccountOrganization, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return nil, invalidAccountSession()
	}
	var result []identitybiz.AccountOrganization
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
		result, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.AccountOrganization, error) {
			var org identitybiz.AccountOrganization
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
	return requirePlatformAdminSessionTx(ctx, tx, raw, false)
}

func requirePlatformAdminSessionTx(ctx context.Context, tx *sql.Tx, raw string, recentOnly bool) (uuid.UUID, error) {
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
	// Avoid joining account_contacts here so callers outside identity do not need
	// read grants on personal contacts to verify platform administrator authority.
	var recent bool
	if err := tx.QueryRowContext(ctx, `SELECT s.authenticated_at > statement_timestamp()-interval '15 minutes'
		FROM account_sessions s JOIN users u ON u.id=s.user_id
		WHERE s.digest=$1 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
		AND u.status='active' AND u.managed_by_tenant_id IS NULL FOR SHARE OF s`, digest[:]).Scan(&recent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, invalidAccountSession()
		}
		return uuid.Nil, err
	}
	var grantedID uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM platform_admins WHERE user_id=$1 FOR SHARE`, userID).Scan(&grantedID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, errs.Forbidden("platform_admin_required", "需要平台管理员权限")
	}
	if err == nil && recentOnly && !recent {
		return uuid.Nil, freshAuthenticationRequired()
	}
	return grantedID, err
}

func requirePlatformAdminReadOnlyTx(ctx context.Context, tx *sql.Tx, raw string) (uuid.UUID, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return uuid.Nil, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var userID uuid.UUID
	var isAdmin bool
	err := tx.QueryRowContext(ctx, `SELECT u.id, EXISTS (SELECT 1 FROM platform_admins a WHERE a.user_id=u.id)
		FROM account_sessions s JOIN users u ON u.id=s.user_id
		WHERE s.digest=$1 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
		AND u.status='active' AND u.managed_by_tenant_id IS NULL`, digest[:]).Scan(&userID, &isAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, invalidAccountSession()
	}
	if err != nil {
		return uuid.Nil, err
	}
	if !isAdmin {
		return uuid.Nil, errs.Forbidden("platform_admin_required", "需要平台管理员权限")
	}
	return userID, nil
}
