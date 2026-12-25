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
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	signInStatePrefix   = "ones_state_"
	signInBrowserPrefix = "ones_browser_"
	signInTicketPrefix  = "ones_ticket_"
)

func hideSignInAuthorityError(err error) error {
	if _, public := errs.As(err); public {
		return invalidSignInTicket()
	}
	return err
}

func invalidSignInTicket() error {
	return errs.Unauthorized("invalid_sign_in_ticket", "组织登录票据无效或已过期")
}

func emergencyCodeRequired() error {
	return errs.Forbidden("emergency_code_required", "需要输入应急登录验证码")
}

func (s *Service) StartSignIn(ctx context.Context, tenantID string) (identitybiz.SignInAttempt, error) {
	if tenantID == "" {
		return identitybiz.SignInAttempt{}, invalidSignInTicket()
	}
	result := identitybiz.SignInAttempt{State: newOpaqueCredential(signInStatePrefix), BrowserToken: newOpaqueCredential(signInBrowserPrefix)}
	state := sha256.Sum256([]byte(result.State))
	browser := sha256.Sum256([]byte(result.BrowserToken))
	err := s.tx.DB().QueryRowContext(ctx, `INSERT INTO sign_in_transactions (state_digest,browser_digest,tenant_id,expires_at)
		SELECT $1,$2,id,statement_timestamp()+interval '10 minutes' FROM tenants WHERE id=$3
		RETURNING expires_at`, state[:], browser[:], tenantID).Scan(&result.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.SignInAttempt{}, invalidSignInTicket()
	}
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, err
}

func (s *Service) SignInOrganization(ctx context.Context, state string) (identitybiz.AccountOrganization, error) {
	if !validOpaqueCredential(state, signInStatePrefix) {
		return identitybiz.AccountOrganization{}, invalidSignInTicket()
	}
	digest := sha256.Sum256([]byte(state))
	var result identitybiz.AccountOrganization
	err := s.tx.DB().QueryRowContext(ctx, `SELECT t.id,t.slug,t.name FROM sign_in_transactions sign
		JOIN tenants t ON t.id=sign.tenant_id WHERE sign.state_digest=$1 AND sign.expires_at>statement_timestamp()`,
		digest[:]).Scan(&result.TenantID, &result.Slug, &result.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.AccountOrganization{}, invalidSignInTicket()
	}
	return result, err
}

func (s *Service) IssueSignInTicket(ctx context.Context, accountToken string, input identitybiz.SignInTicketInput) (string, identitybiz.AccountOrganization, error) {
	org, err := s.SignInOrganization(ctx, input.State)
	if err != nil {
		return "", identitybiz.AccountOrganization{}, err
	}
	account, err := s.ResolveAccountSession(ctx, accountToken)
	if err != nil {
		return "", identitybiz.AccountOrganization{}, err
	}
	userID, err := uuid.Parse(account.UserID)
	if err != nil {
		return "", identitybiz.AccountOrganization{}, err
	}
	accountDigest := sha256.Sum256([]byte(accountToken))
	var challenge verifiedChallenge
	var hasChallenge bool
	var preSSOReq, preRecentPassword, preMember, preEmergencyOwner bool
	if err := s.tx.DB().QueryRowContext(ctx, `SELECT
		COALESCE((SELECT sso_required FROM tenant_sign_in_policies WHERE tenant_id=$1),false),
		COALESCE((SELECT s.method='password' AND s.authenticated_at>statement_timestamp()-interval '15 minutes'
			FROM account_sessions s WHERE s.digest=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()),false),
		EXISTS (SELECT 1 FROM tenant_members m WHERE (m.tenant_id,m.user_id)=($1,$3) AND m.disabled_at IS NULL AND m.left_at IS NULL),
		EXISTS (
			SELECT 1 FROM tenant_emergency_accounts e
			JOIN tenant_admins a ON (a.tenant_id,a.member_id)=(e.tenant_id,e.member_id)
			JOIN tenant_members m ON (m.tenant_id,m.id)=(e.tenant_id,e.member_id)
			JOIN users u ON u.id=m.user_id
			WHERE e.tenant_id=$1 AND m.user_id=$3 AND a.role='owner'
				AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL
				AND u.status='active' AND u.managed_by_tenant_id IS NULL
		)`, org.TenantID, accountDigest[:], userID).
		Scan(&preSSOReq, &preRecentPassword, &preMember, &preEmergencyOwner); err != nil {
		return "", identitybiz.AccountOrganization{}, err
	}
	if preSSOReq {
		if !preMember {
			return "", identitybiz.AccountOrganization{}, invalidSignInTicket()
		}
		if !preEmergencyOwner || !preRecentPassword {
			return "", identitybiz.AccountOrganization{}, ssoRequired()
		}
		if input.ChallengeID == "" && input.Code == "" {
			return "", identitybiz.AccountOrganization{}, emergencyCodeRequired()
		}
		// Count the attempt outside the transaction so rollbacks cannot undo guesses.
		challenge, err = s.verifyChallenge(ctx, input.ChallengeID, input.Code, input.BrowserToken, identitybiz.VerificationPurposeEmergency, &userID, true)
		if err != nil {
			return "", identitybiz.AccountOrganization{}, err
		}
		hasChallenge = true
	}

	ticket := newOpaqueCredential(signInTicketPrefix)
	key := sha256.Sum256([]byte(ticket))
	stateDigest := sha256.Sum256([]byte(input.State))
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, org.TenantID, false); err != nil {
			return err
		}
		memberID, err := lockMemberForAccount(ctx, tx, org.TenantID, userID)
		if err != nil {
			return err
		}
		if memberID == "" {
			return invalidSignInTicket()
		}
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return hideSignInAuthorityError(err)
		}
		liveAccount, err := scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL+` FOR SHARE OF s`, accountDigest[:]))
		if err != nil {
			return hideSignInAuthorityError(err)
		}
		var recent bool
		if err := tx.QueryRowContext(ctx, `SELECT authenticated_at>statement_timestamp()-interval '15 minutes'
			FROM account_sessions WHERE digest=$1`, accountDigest[:]).Scan(&recent); err != nil {
			return err
		}
		policy, err := loadSignInPolicy(ctx, tx, org.TenantID)
		if err != nil {
			return err
		}
		emergency := false
		if policy.SSORequired {
			emergencyOwner, err := isEmergencyOwnerTx(ctx, tx, org.TenantID, memberID)
			if err != nil {
				return err
			}
			if !emergencyOwner || liveAccount.Method != "password" || !recent {
				return ssoRequired()
			}
			if !hasChallenge {
				if input.ChallengeID == "" && input.Code == "" {
					return emergencyCodeRequired()
				}
				return invalidVerificationCode(true)
			}
			if err := requirePersonalVerifiedContactTx(ctx, tx, userID, challenge.kind, challenge.target); err != nil {
				if errs.HasCode(err, "invalid_verification_code") {
					return invalidVerificationCode(true)
				}
				return err
			}
			if err := consumeChallengeTx(ctx, tx, challenge, identitybiz.VerificationPurposeEmergency, userID, true); err != nil {
				return err
			}
			emergency = true
		}
		var liveState []byte
		err = tx.QueryRowContext(ctx, `SELECT state_digest FROM sign_in_transactions
			WHERE (state_digest,tenant_id)=($1,$2) AND expires_at>=statement_timestamp()+interval '60 seconds'
			FOR UPDATE`, stateDigest[:], org.TenantID).Scan(&liveState)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidSignInTicket()
		}
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO sign_in_tickets (digest,state_digest,account_session_digest,issued_at,expires_at,emergency)
			VALUES ($1,$2,$3,statement_timestamp(),statement_timestamp()+interval '60 seconds',$4)
			ON CONFLICT (state_digest) DO NOTHING`, key[:], stateDigest[:], accountDigest[:], emergency)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err == nil && count != 1 {
			return invalidSignInTicket()
		}
		return err
	})
	if err != nil {
		return "", identitybiz.AccountOrganization{}, err
	}
	return ticket, org, nil
}

func (s *Service) RedeemSignInTicket(ctx context.Context, tenantID, state, ticket, browserToken, requestID string) (identitybiz.MemberSessionCredential, error) {
	if tenantID == "" || !validOpaqueCredential(state, signInStatePrefix) ||
		!validOpaqueCredential(ticket, signInTicketPrefix) || !validOpaqueCredential(browserToken, signInBrowserPrefix) {
		return identitybiz.MemberSessionCredential{}, invalidSignInTicket()
	}
	key := sha256.Sum256([]byte(ticket))
	stateDigest := sha256.Sum256([]byte(state))
	browser := sha256.Sum256([]byte(browserToken))
	var userID uuid.UUID
	var accountDigest []byte
	var emergency bool
	err := s.tx.DB().QueryRowContext(ctx, `SELECT a.user_id,a.digest,ticket.emergency
		FROM sign_in_transactions sign JOIN sign_in_tickets ticket ON ticket.state_digest=sign.state_digest
		JOIN account_sessions a ON a.digest=ticket.account_session_digest
		WHERE (ticket.digest,sign.state_digest,sign.browser_digest,sign.tenant_id)=($1,$2,$3,$4)
		AND ticket.expires_at>statement_timestamp() AND sign.expires_at>statement_timestamp()
		AND a.revoked_at IS NULL AND a.expires_at>statement_timestamp()`, key[:], stateDigest[:], browser[:], tenantID).
		Scan(&userID, &accountDigest, &emergency)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.MemberSessionCredential{}, invalidSignInTicket()
	}
	if err != nil {
		return identitybiz.MemberSessionCredential{}, err
	}
	if emergency && s.secrets == nil {
		return identitybiz.MemberSessionCredential{}, identityKeyRequired()
	}
	var result identitybiz.MemberSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
			return err
		}
		memberID, err := lockMemberForAccount(ctx, tx, tenantID, userID)
		if err != nil {
			return err
		}
		if memberID == "" {
			return invalidSignInTicket()
		}
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return hideSignInAuthorityError(err)
		}
		account, err := scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL+` FOR SHARE OF s`, accountDigest))
		if err != nil {
			return hideSignInAuthorityError(err)
		}
		var recent bool
		if err := tx.QueryRowContext(ctx, `SELECT authenticated_at>statement_timestamp()-interval '15 minutes'
			FROM account_sessions WHERE digest=$1`, accountDigest).Scan(&recent); err != nil {
			return err
		}
		// Delete the state and its dependent ticket atomically. Comparing
		// all original coordinates again also serializes parallel exchanges.
		var consumed []byte
		err = tx.QueryRowContext(ctx, `DELETE FROM sign_in_transactions sign WHERE
			(sign.state_digest,sign.browser_digest,sign.tenant_id)=($2,$3,$4)
			AND sign.expires_at>statement_timestamp() AND EXISTS (
				SELECT 1 FROM sign_in_tickets ticket WHERE
				(ticket.digest,ticket.state_digest,ticket.account_session_digest,ticket.emergency)=($1,$2,$5,$6)
				AND ticket.expires_at>statement_timestamp()
			) RETURNING sign.state_digest`, key[:], stateDigest[:], browser[:], tenantID, accountDigest, emergency).Scan(&consumed)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidSignInTicket()
		}
		if err != nil {
			return err
		}
		policy, err := loadSignInPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if emergency {
			emergencyOwner, err := isEmergencyOwnerTx(ctx, tx, tenantID, memberID)
			if err != nil {
				return err
			}
			if !emergencyOwner || account.Method != "password" || !recent {
				return ssoRequired()
			}
			result, err = issueMemberSession(ctx, tx, tenantID, memberID, userID, "emergency",
				&memberSessionOrigin{digest: accountDigest, authenticatedAt: account.AuthenticatedAt, expiresAt: account.ExpiresAt})
			if err != nil {
				return err
			}
			var orgName string
			var occurredAt time.Time
			if err := tx.QueryRowContext(ctx, `SELECT name,statement_timestamp() FROM tenants WHERE id=$1`, tenantID).Scan(&orgName, &occurredAt); err != nil {
				return err
			}
			if err := appendIdentityAudit(ctx, tx, tenantID, memberID, requestID, "emergency_sign_in", nil,
				map[string]any{"userId": userID.String()}); err != nil {
				return err
			}
			return s.queueEmergencyAccessMailsTx(ctx, tx, tenantID, orgName, result.Name, occurredAt.UTC())
		}
		if policy.SSORequired {
			return ssoRequired()
		}
		result, err = issueMemberSession(ctx, tx, tenantID, memberID, userID, account.Method,
			&memberSessionOrigin{digest: accountDigest, authenticatedAt: account.AuthenticatedAt, expiresAt: account.ExpiresAt})
		return err
	})
	return result, err
}

// CleanupExpiredMemberSessions keeps a bound on each pass of the existing
// worker and removes child records before their referenced account sessions.
func (s *Service) CleanupExpiredMemberSessions(ctx context.Context) (int64, error) {
	db := s.tx.DB()
	if db == nil {
		return 0, platformdb.ErrNilDB
	}
	member, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT digest FROM member_sessions WHERE expires_at<=statement_timestamp()
		ORDER BY expires_at,digest LIMIT 500 FOR UPDATE SKIP LOCKED
	) DELETE FROM member_sessions USING expired WHERE member_sessions.digest=expired.digest`)
	if err != nil {
		return 0, err
	}
	transactions, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT sign.state_digest FROM sign_in_transactions sign WHERE sign.expires_at<=statement_timestamp()
		OR EXISTS (SELECT 1 FROM sign_in_tickets t WHERE t.state_digest=sign.state_digest
			AND t.expires_at<=statement_timestamp())
		ORDER BY sign.expires_at,sign.state_digest LIMIT 500 FOR UPDATE OF sign SKIP LOCKED
	) DELETE FROM sign_in_transactions sign USING expired WHERE sign.state_digest=expired.state_digest`)
	if err != nil {
		return 0, err
	}
	connections, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT state_digest FROM connection_sign_ins WHERE expires_at<=statement_timestamp()
		ORDER BY expires_at,state_digest LIMIT 500 FOR UPDATE SKIP LOCKED
	) DELETE FROM connection_sign_ins USING expired WHERE connection_sign_ins.state_digest=expired.state_digest`)
	if err != nil {
		return 0, err
	}
	accounts, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT a.digest FROM account_sessions a WHERE a.expires_at<=statement_timestamp()
		AND NOT EXISTS (SELECT 1 FROM member_sessions m WHERE m.account_session_digest=a.digest)
		AND NOT EXISTS (SELECT 1 FROM sign_in_tickets t WHERE t.account_session_digest=a.digest)
		ORDER BY a.expires_at,a.digest LIMIT 500 FOR UPDATE OF a SKIP LOCKED
	) DELETE FROM account_sessions a USING expired WHERE a.digest=expired.digest`)
	if err != nil {
		return 0, err
	}
	// Retain challenges for 24 hours past expiry so the daily target cap stays intact.
	challenges, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT id FROM verification_challenges WHERE expires_at<=statement_timestamp()-interval '24 hours'
		ORDER BY expires_at,id LIMIT 500 FOR UPDATE SKIP LOCKED
	) DELETE FROM verification_challenges USING expired WHERE verification_challenges.id=expired.id`)
	if err != nil {
		return 0, err
	}
	messages, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT id FROM identity_messages
		WHERE expires_at<=statement_timestamp()
		AND (leased_until IS NULL OR leased_until<=statement_timestamp())
		ORDER BY expires_at,id LIMIT 500 FOR UPDATE SKIP LOCKED
	) DELETE FROM identity_messages USING expired WHERE identity_messages.id=expired.id`)
	if err != nil {
		return 0, err
	}
	invitations, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT tenant_id,id FROM tenant_invitations
		WHERE COALESCE(accepted_at,declined_at,revoked_at,expires_at)<=statement_timestamp()-interval '90 days'
		ORDER BY expires_at,tenant_id,id LIMIT 500 FOR UPDATE SKIP LOCKED
	) DELETE FROM tenant_invitations USING expired
	WHERE (tenant_invitations.tenant_id,tenant_invitations.id)=(expired.tenant_id,expired.id)`)
	if err != nil {
		return 0, err
	}
	n, err := member.RowsAffected()
	if err != nil {
		return 0, err
	}
	txCount, err := transactions.RowsAffected()
	if err != nil {
		return 0, err
	}
	connectionCount, err := connections.RowsAffected()
	if err != nil {
		return 0, err
	}
	acctCount, err := accounts.RowsAffected()
	if err != nil {
		return 0, err
	}
	challengeCount, err := challenges.RowsAffected()
	if err != nil {
		return 0, err
	}
	msgCount, err := messages.RowsAffected()
	if err != nil {
		return 0, err
	}
	invCount, err := invitations.RowsAffected()
	return n + txCount + connectionCount + acctCount + challengeCount + msgCount + invCount, err
}
