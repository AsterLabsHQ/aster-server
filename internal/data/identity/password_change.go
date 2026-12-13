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
)

func loginTemporarilyLocked() error {
	return errs.TooManyRequests("login_temporarily_locked", "连续输错密码次数过多，请稍后再试")
}

func invalidCurrentPassword() error {
	return errs.Forbidden("invalid_current_password", "当前密码不正确")
}

func (s *Service) verifyPasswordChange(ctx context.Context, userID uuid.UUID, current, replacement string) (string, string, error) {
	if err := validatePassword(replacement); err != nil {
		return "", "", err
	}
	var previous sql.NullString
	var locked bool
	err := s.tx.DB().QueryRowContext(ctx, `SELECT password_hash,COALESCE(locked_until>statement_timestamp(),false)
		FROM account_passwords WHERE user_id=$1`, userID).Scan(&previous, &locked)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !previous.Valid {
		return "", "", conflict("password_login_not_configured", "当前账号没有本地登录密码")
	}
	if err != nil {
		return "", "", err
	}
	if len(current) > 256 {
		current = ""
	}
	if locked {
		if _, err := verifyPasswordHash(ctx, current, ""); err != nil {
			return "", "", err
		}
		return "", "", loginTemporarilyLocked()
	}
	match, err := verifyPasswordHash(ctx, current, previous.String)
	if err != nil {
		return "", "", err
	}
	if !match {
		if err := s.recordPasswordFailure(ctx, userID, previous.String); err != nil {
			return "", "", err
		}
		return "", "", invalidCurrentPassword()
	}
	hash, err := hashPassword(ctx, replacement)
	return previous.String, hash, err
}

func lockCurrentPassword(ctx context.Context, tx *sql.Tx, userID uuid.UUID, previous string) error {
	var unchanged, locked bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(password_hash=$2,false),
		COALESCE(locked_until>statement_timestamp(),false) FROM account_passwords WHERE user_id=$1 FOR UPDATE`,
		userID, previous).Scan(&unchanged, &locked)
	if err != nil {
		return err
	}
	if locked {
		return loginTemporarilyLocked()
	}
	if !unchanged {
		return invalidCurrentPassword()
	}
	return nil
}

// replaceAccountPassword revokes all sessions and open setup links. The caller
// may issue the replacement session after this operation in the same transaction.
func replaceAccountPassword(ctx context.Context, tx *sql.Tx, userID uuid.UUID, hash string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE account_passwords SET password_hash=$2,password_set_at=clock_timestamp(),
		failed_attempts=0,locked_until=NULL WHERE user_id=$1`, userID, hash); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE account_setups SET revoked_at=GREATEST(clock_timestamp(),created_at)
		WHERE user_id=$1 AND consumed_at IS NULL AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET revoked_at=GREATEST(clock_timestamp(),authenticated_at)
		WHERE user_id=$1 AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at=GREATEST(clock_timestamp(),created_at)
		WHERE user_id=$1 AND revoked_at IS NULL`, userID)
	return err
}

func (s *Service) ChangePassword(ctx context.Context, actor authz.Subject, token, current, replacement string) (identitybiz.MemberSessionCredential, error) {
	if actor.Kind() != authz.Member {
		return identitybiz.MemberSessionCredential{}, applicationOperationForbidden()
	}
	session, err := s.ResolveMemberSession(ctx, actor.TenantID(), token)
	if err != nil {
		return identitybiz.MemberSessionCredential{}, err
	}
	if session.MemberID != actor.MemberID() {
		return identitybiz.MemberSessionCredential{}, invalidMemberSession()
	}
	if time.Since(session.AuthenticatedAt) >= 15*time.Minute {
		return identitybiz.MemberSessionCredential{}, freshAuthenticationRequired()
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return identitybiz.MemberSessionCredential{}, err
	}
	var managed bool
	err = s.tx.DB().QueryRowContext(ctx, `SELECT managed_by_tenant_id IS NOT DISTINCT FROM $2 FROM users WHERE id=$1`,
		userID, actor.TenantID()).Scan(&managed)
	if err != nil {
		return identitybiz.MemberSessionCredential{}, err
	}
	if !managed {
		return identitybiz.MemberSessionCredential{}, errs.Forbidden("account_password_required", "个人账号须在账号中心修改密码")
	}
	previous, hash, err := s.verifyPasswordChange(ctx, userID, current, replacement)
	if err != nil {
		return identitybiz.MemberSessionCredential{}, err
	}
	var result identitybiz.MemberSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if err := lockPasswordSessionAccount(ctx, tx, actor.TenantID(), actor.MemberID(), userID); err != nil {
			return err
		}
		if err := lockCurrentPassword(ctx, tx, userID, previous); err != nil {
			return err
		}
		if err := RequireRecentMemberSession(ctx, tx, actor.TenantID(), actor.MemberID(), token); err != nil {
			return err
		}
		if err := replaceAccountPassword(ctx, tx, userID, hash); err != nil {
			return err
		}
		result, err = issueMemberSession(ctx, tx, actor.TenantID(), actor.MemberID(), userID, "password", nil)
		return err
	})
	return result, err
}

func (s *Service) ChangeAccountPassword(ctx context.Context, token, current, replacement string) (identitybiz.AccountSessionCredential, error) {
	session, err := s.ResolveAccountSession(ctx, token)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	if time.Since(session.AuthenticatedAt) >= 15*time.Minute {
		return identitybiz.AccountSessionCredential{}, freshAuthenticationRequired()
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	previous, hash, err := s.verifyPasswordChange(ctx, userID, current, replacement)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	digest := sha256.Sum256([]byte(token))
	var result identitybiz.AccountSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return err
		}
		if err := lockCurrentPassword(ctx, tx, userID, previous); err != nil {
			return err
		}
		var recent bool
		err := tx.QueryRowContext(ctx, `SELECT s.authenticated_at>statement_timestamp()-interval '15 minutes'
			FROM account_sessions s JOIN users u ON u.id=s.user_id
			WHERE s.digest=$1 AND s.user_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
			AND u.status='active' AND u.managed_by_tenant_id IS NULL FOR SHARE OF s`, digest[:], userID).Scan(&recent)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidAccountSession()
		}
		if err != nil {
			return err
		}
		if !recent {
			return freshAuthenticationRequired()
		}
		if err := replaceAccountPassword(ctx, tx, userID, hash); err != nil {
			return err
		}
		result, err = issueAccountSession(ctx, tx, userID, "password")
		return err
	})
	return result, err
}
