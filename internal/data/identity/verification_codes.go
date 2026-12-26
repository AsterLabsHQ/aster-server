package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const (
	verifyBrowserPrefix         = "ones_verify_"
	verificationCodeTemplate    = "verification_code"
	emergencyAccessMailTemplate = "emergency_access"
	verificationDailyLimit      = 10
	verificationResendInterval  = 60 * time.Second
	identityMailRetryBase       = 5 * time.Second
	identityMailRetryLimit      = 2 * time.Minute
)

var errIdentityMailSealed = errors.New("identity mail payload could not be opened")

type sealedVerificationPayload struct {
	Template string `json:"template"`
	Purpose  string `json:"purpose"`
	Code     string `json:"code"`
	Target   string `json:"target"`
}

type sealedEmergencyAccessPayload struct {
	Template         string    `json:"template"`
	Target           string    `json:"target"`
	OrganizationName string    `json:"organizationName"`
	ActorName        string    `json:"actorName"`
	OccurredAt       time.Time `json:"occurredAt"`
}

type verifiedChallenge struct {
	id            uuid.UUID
	kind          string
	target        string
	userID        uuid.NullUUID
	browserDigest []byte
}

func invalidVerificationCode(signedIn bool) error {
	if signedIn {
		return errs.Forbidden("invalid_verification_code", "验证码无效或已过期")
	}
	return errs.Unauthorized("invalid_verification_code", "验证码无效或已过期")
}

func verificationCodeRateLimited(message string) error {
	return errs.TooManyRequests("verification_code_rate_limited", message)
}

func invalidVerificationPurpose() error {
	return invalid("invalid_verification_purpose", "验证码用途无效")
}

func invalidVerificationKind() error {
	return invalid("invalid_verification_kind", "当前仅支持邮箱验证码")
}

func contactTaken() error {
	return conflict("contact_taken", "该联系方式已被使用")
}

func lastAccountContact() error {
	return conflict("last_account_contact", "至少保留一个账号联系方式")
}

func accountContactNotFound() error {
	return errs.NotFound("account_contact_not_found", "未找到该联系方式")
}

func registrationClosed() error {
	return errs.Forbidden("registration_closed", "当前未开放账号注册")
}

const hasOpenValidInvitationSQL = `SELECT EXISTS (
	SELECT 1 FROM tenant_invitations i
	JOIN tenant_admins a ON (a.tenant_id, a.member_id) = (i.tenant_id, i.invited_by_member_id)
	JOIN tenant_members im ON (im.tenant_id, im.id) = (a.tenant_id, a.member_id)
	LEFT JOIN users iu ON iu.id = im.user_id
	WHERE i.target = $1
		AND i.accepted_at IS NULL AND i.declined_at IS NULL AND i.revoked_at IS NULL
		AND i.expires_at > statement_timestamp()
		AND im.disabled_at IS NULL AND im.left_at IS NULL
		AND (im.user_id IS NULL OR iu.status = 'active')
)`

func hasOpenValidInvitationTx(ctx context.Context, tx *sql.Tx, target string) (bool, error) {
	var open bool
	err := tx.QueryRowContext(ctx, hasOpenValidInvitationSQL, target).Scan(&open)
	return open, err
}

func generateVerificationCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func identityMessageSealScope(id uuid.UUID) string {
	return "identity_messages:" + id.String() + ":payload_sealed"
}

func validVerificationPurpose(purpose string) bool {
	switch purpose {
	case identitybiz.VerificationPurposeSignIn,
		identitybiz.VerificationPurposeResetPassword,
		identitybiz.VerificationPurposeAddContact,
		identitybiz.VerificationPurposeRegister,
		identitybiz.VerificationPurposeEmergency:
		return true
	default:
		return false
	}
}

func requireAccountSession(ctx context.Context, tx *sql.Tx, userID uuid.UUID, raw string, recentOnly bool) error {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var recent bool
	err := tx.QueryRowContext(ctx, `SELECT s.authenticated_at > statement_timestamp()-interval '15 minutes'
		FROM account_sessions s JOIN users u ON u.id=s.user_id
		WHERE s.digest=$1 AND s.user_id=$2 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
		AND u.status='active' AND u.managed_by_tenant_id IS NULL FOR SHARE OF s`, digest[:], userID).Scan(&recent)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidAccountSession()
	}
	if err == nil && recentOnly && !recent {
		return freshAuthenticationRequired()
	}
	return err
}

func (s *Service) checkRecentAccountSession(ctx context.Context, raw string) (uuid.UUID, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return uuid.Nil, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(raw))
	var userID uuid.UUID
	var recent bool
	err := s.tx.DB().QueryRowContext(ctx, `SELECT s.user_id, s.authenticated_at > statement_timestamp()-interval '15 minutes'
		FROM account_sessions s JOIN users u ON u.id=s.user_id
		WHERE s.digest=$1 AND s.revoked_at IS NULL AND s.expires_at>statement_timestamp()
		AND u.status='active' AND u.managed_by_tenant_id IS NULL`, digest[:]).Scan(&userID, &recent)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, invalidAccountSession()
	}
	if err != nil {
		return uuid.Nil, err
	}
	if !recent {
		return uuid.Nil, freshAuthenticationRequired()
	}
	return userID, nil
}

// RequestVerificationCode always stores a challenge so anonymous callers see
// the same response and request work whether or not an account owns the target.
func (s *Service) RequestVerificationCode(ctx context.Context, accountToken string, input identitybiz.RequestVerificationCodeInput) (identitybiz.VerificationChallenge, error) {
	if s.secrets == nil {
		return identitybiz.VerificationChallenge{}, identityKeyRequired()
	}
	if !validVerificationPurpose(input.Purpose) {
		return identitybiz.VerificationChallenge{}, invalidVerificationPurpose()
	}
	if input.Kind != "email" {
		return identitybiz.VerificationChallenge{}, invalidVerificationKind()
	}
	target, ok := identitybiz.NormalizeContact("email", input.Target)
	if !ok {
		return identitybiz.VerificationChallenge{}, invalidAccountContact()
	}
	var callerID uuid.UUID
	requiresSession := input.Purpose == identitybiz.VerificationPurposeAddContact || input.Purpose == identitybiz.VerificationPurposeEmergency
	if requiresSession {
		session, err := s.ResolveAccountSession(ctx, accountToken)
		if err != nil {
			return identitybiz.VerificationChallenge{}, err
		}
		callerID, err = uuid.Parse(session.UserID)
		if err != nil {
			return identitybiz.VerificationChallenge{}, err
		}
	}

	challengeID, err := platformid.NewUUIDv7()
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	messageID, err := platformid.NewUUIDv7()
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	code, err := generateVerificationCode()
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	codeMAC, err := s.secrets.codeMAC(challengeID, input.Purpose, target, code)
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	rawPayload, err := json.Marshal(sealedVerificationPayload{
		Template: verificationCodeTemplate,
		Purpose:  input.Purpose,
		Code:     code,
		Target:   target,
	})
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	sealedPayload, err := s.secrets.seal(identityMessageSealScope(messageID), string(rawPayload))
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	browserToken := newOpaqueCredential(verifyBrowserPrefix)
	browserDigest := sha256.Sum256([]byte(browserToken))

	var createdAt, expiresAt time.Time
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261225,hashtext($1))`, input.Kind+":"+target); err != nil {
			return err
		}
		if requiresSession {
			if err := requireAccountSession(ctx, tx, callerID, accountToken, false); err != nil {
				return err
			}
		}
		var recent bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM verification_challenges
			WHERE (kind,target,purpose)=($1,$2,$3) AND created_at>statement_timestamp()-interval '60 seconds'
		)`, input.Kind, target, input.Purpose).Scan(&recent); err != nil {
			return err
		}
		if recent {
			return verificationCodeRateLimited("请稍后再重新获取验证码")
		}
		var dailyCount int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM verification_challenges
			WHERE (kind,target)=($1,$2) AND created_at>statement_timestamp()-interval '24 hours'`,
			input.Kind, target).Scan(&dailyCount); err != nil {
			return err
		}
		if dailyCount >= verificationDailyLimit {
			return verificationCodeRateLimited("今日验证码发送次数已达上限，请明天再试")
		}

		var userID uuid.NullUUID
		var queueMail bool
		switch input.Purpose {
		case identitybiz.VerificationPurposeAddContact:
			userID = uuid.NullUUID{UUID: callerID, Valid: true}
			queueMail = true
		case identitybiz.VerificationPurposeEmergency:
			var owns bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM account_contacts
				WHERE user_id=$1 AND (kind,normalized_value)=($2,$3) AND verified_at IS NOT NULL
			)`, callerID, input.Kind, target).Scan(&owns); err != nil {
				return err
			}
			if !owns {
				return accountContactNotFound()
			}
			userID = uuid.NullUUID{UUID: callerID, Valid: true}
			queueMail = true
		case identitybiz.VerificationPurposeRegister:
			settings, err := loadPlatformSettingsTx(ctx, tx, input.SingleAddress)
			if err != nil {
				return err
			}
			if settings.RegistrationOpen {
				queueMail = true
			} else {
				queueMail, err = hasOpenValidInvitationTx(ctx, tx, target)
				if err != nil {
					return err
				}
			}
		default:
			var foundID uuid.UUID
			err := tx.QueryRowContext(ctx, `SELECT u.id FROM account_contacts c JOIN users u ON u.id=c.user_id
				WHERE (c.kind,c.normalized_value)=($1,$2) AND c.verified_at IS NOT NULL
				AND u.status='active' AND u.managed_by_tenant_id IS NULL`, input.Kind, target).Scan(&foundID)
			if err == nil {
				userID = uuid.NullUUID{UUID: foundID, Valid: true}
				queueMail = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		if err := tx.QueryRowContext(ctx, `INSERT INTO verification_challenges
			(id,purpose,kind,target,user_id,code_mac,browser_digest,created_at,expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,statement_timestamp(),statement_timestamp()+interval '10 minutes')
			RETURNING created_at,expires_at`,
			challengeID, input.Purpose, input.Kind, target, userID, codeMAC, browserDigest[:]).
			Scan(&createdAt, &expiresAt); err != nil {
			return err
		}
		if queueMail {
			if _, err := tx.ExecContext(ctx, `INSERT INTO identity_messages
				(id,target,template,payload_sealed,next_attempt_at,created_at,expires_at)
				VALUES ($1,$2,$3,$4,statement_timestamp(),statement_timestamp(),$5)`,
				messageID, target, verificationCodeTemplate, sealedPayload, expiresAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return identitybiz.VerificationChallenge{}, err
	}
	return identitybiz.VerificationChallenge{
		ChallengeID:  challengeID.String(),
		ExpiresAt:    expiresAt.UTC(),
		ResendAfter:  createdAt.Add(verificationResendInterval).UTC(),
		BrowserToken: browserToken,
	}, nil
}

// verifyChallenge counts the attempt before it looks at the code, in a statement
// of its own. Parallel guesses cannot pass the limit, and a rollback of the caller
// cannot undo the count. Requests of another browser do not use up attempts.
func (s *Service) verifyChallenge(ctx context.Context, rawChallengeID, code, browserToken, purpose string, expectedUserID *uuid.UUID, signedIn bool) (verifiedChallenge, error) {
	if s.secrets == nil {
		return verifiedChallenge{}, identityKeyRequired()
	}
	challengeID, err := uuid.Parse(rawChallengeID)
	if err != nil || !validOpaqueCredential(browserToken, verifyBrowserPrefix) || len(code) > 64 {
		return verifiedChallenge{}, invalidVerificationCode(signedIn)
	}
	browserDigest := sha256.Sum256([]byte(browserToken))
	challenge := verifiedChallenge{id: challengeID, browserDigest: browserDigest[:]}
	var codeMAC []byte
	err = s.tx.DB().QueryRowContext(ctx, `UPDATE verification_challenges SET attempts=attempts+1
		WHERE id=$1 AND purpose=$2 AND browser_digest=$3 AND consumed_at IS NULL AND expires_at>statement_timestamp()
		AND attempts<5 AND ($4::uuid IS NULL OR user_id=$4) RETURNING kind,target,user_id,code_mac`,
		challengeID, purpose, browserDigest[:], expectedUserID).
		Scan(&challenge.kind, &challenge.target, &challenge.userID, &codeMAC)
	if errors.Is(err, sql.ErrNoRows) {
		return verifiedChallenge{}, invalidVerificationCode(signedIn)
	}
	if err != nil {
		return verifiedChallenge{}, err
	}
	expectedMAC, err := s.secrets.codeMAC(challengeID, purpose, challenge.target, code)
	if err != nil {
		return verifiedChallenge{}, err
	}
	if !hmac.Equal(expectedMAC, codeMAC) {
		return verifiedChallenge{}, invalidVerificationCode(signedIn)
	}
	return challenge, nil
}

func consumeChallengeTx(ctx context.Context, tx *sql.Tx, challenge verifiedChallenge, purpose string, userID uuid.UUID, signedIn bool) error {
	var consumed uuid.UUID
	err := tx.QueryRowContext(ctx, `UPDATE verification_challenges
		SET consumed_at=statement_timestamp()
		WHERE id=$1 AND purpose=$2 AND browser_digest=$3 AND user_id=$4
		AND consumed_at IS NULL AND expires_at>statement_timestamp()
		RETURNING id`, challenge.id, purpose, challenge.browserDigest, userID).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidVerificationCode(signedIn)
	}
	return err
}

func requirePersonalVerifiedContactTx(ctx context.Context, tx *sql.Tx, userID uuid.UUID, kind, target string) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM account_contacts c JOIN users u ON u.id=c.user_id
		WHERE c.user_id=$1 AND (c.kind,c.normalized_value)=($2,$3)
		AND c.verified_at IS NOT NULL AND u.status='active' AND u.managed_by_tenant_id IS NULL`,
		userID, kind, target).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidVerificationCode(false)
	}
	return err
}

// AccountCodeLogin verifies a sign-in code and issues the account session and
// optional single-organization member session.
func (s *Service) AccountCodeLogin(ctx context.Context, memberTenantID, challengeID, code, browserToken string) (identitybiz.AccountSessionCredential, *identitybiz.MemberSessionCredential, error) {
	challenge, err := s.verifyChallenge(ctx, challengeID, code, browserToken, identitybiz.VerificationPurposeSignIn, nil, false)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, nil, err
	}
	if !challenge.userID.Valid {
		return identitybiz.AccountSessionCredential{}, nil, invalidVerificationCode(false)
	}
	userID := challenge.userID.UUID
	var account identitybiz.AccountSessionCredential
	var member *identitybiz.MemberSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var memberID string
		if memberTenantID != "" {
			if err := lockTenantDirectory(ctx, tx, memberTenantID, false); err != nil {
				return err
			}
			memberID, err = lockMemberForAccount(ctx, tx, memberTenantID, userID)
			if err != nil {
				return err
			}
		}
		active, err := lockUserAccount(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !active {
			return invalidVerificationCode(false)
		}
		if err := requirePersonalVerifiedContactTx(ctx, tx, userID, challenge.kind, challenge.target); err != nil {
			return err
		}
		if err := requirePlatformMethodAllowedTx(ctx, tx, identitybiz.SignInMethodCode); err != nil {
			return err
		}
		if err := consumeChallengeTx(ctx, tx, challenge, identitybiz.VerificationPurposeSignIn, userID, false); err != nil {
			return err
		}
		account, err = issueAccountSession(ctx, tx, userID, "code")
		if err != nil || memberID == "" {
			return err
		}
		credential, err := issueMemberSession(ctx, tx, memberTenantID, memberID, userID, "code",
			&memberSessionOrigin{digest: digestAccountSession(account.Token), authenticatedAt: account.AuthenticatedAt, expiresAt: account.ExpiresAt})
		if errs.HasCode(err, codePasswordSignInDisabled) || errs.HasCode(err, codeSSORequired) {
			return nil
		}
		if err != nil {
			return err
		}
		member = &credential
		return nil
	})
	return account, member, err
}

// ResetAccountPassword replaces or sets the first password of a personal
// account, revokes prior sessions, and issues a fresh account session.
func (s *Service) ResetAccountPassword(ctx context.Context, challengeID, code, browserToken, newPassword string) (identitybiz.AccountSessionCredential, error) {
	if s.secrets == nil {
		return identitybiz.AccountSessionCredential{}, identityKeyRequired()
	}
	if err := validatePassword(newPassword); err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	challenge, err := s.verifyChallenge(ctx, challengeID, code, browserToken, identitybiz.VerificationPurposeResetPassword, nil, false)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	if !challenge.userID.Valid {
		return identitybiz.AccountSessionCredential{}, invalidVerificationCode(false)
	}
	hash, err := hashPassword(ctx, newPassword)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	userID := challenge.userID.UUID
	var result identitybiz.AccountSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		active, err := lockUserAccount(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !active {
			return invalidVerificationCode(false)
		}
		if err := requirePersonalVerifiedContactTx(ctx, tx, userID, challenge.kind, challenge.target); err != nil {
			return err
		}
		if err := requirePlatformMethodAllowedTx(ctx, tx, identitybiz.SignInMethodPassword); err != nil {
			return err
		}
		// Accounts created without a password setup link may not yet have a password row.
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_passwords (user_id) VALUES ($1) ON CONFLICT DO NOTHING`, userID); err != nil {
			return err
		}
		if err := lockPasswordRow(ctx, tx, userID); err != nil {
			return err
		}
		if err := consumeChallengeTx(ctx, tx, challenge, identitybiz.VerificationPurposeResetPassword, userID, false); err != nil {
			return err
		}
		if err := replaceAccountPassword(ctx, tx, userID, hash); err != nil {
			return err
		}
		if err := appendAccountPasswordAudit(ctx, tx, userID, "password_reset"); err != nil {
			return err
		}
		result, err = issueAccountSession(ctx, tx, userID, "code")
		return err
	})
	return result, err
}

func consumeRegistrationChallengeTx(ctx context.Context, tx *sql.Tx, challenge verifiedChallenge) error {
	var consumed uuid.UUID
	err := tx.QueryRowContext(ctx, `UPDATE verification_challenges
		SET consumed_at=statement_timestamp()
		WHERE id=$1 AND purpose=$2 AND browser_digest=$3 AND user_id IS NULL
		AND consumed_at IS NULL AND expires_at>statement_timestamp()
		RETURNING id`, challenge.id, identitybiz.VerificationPurposeRegister, challenge.browserDigest).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidVerificationCode(false)
	}
	return err
}

// RegisterAccount verifies a registration code, creates a personal account with
// its verified email and optional password, and issues an account session.
func (s *Service) RegisterAccount(ctx context.Context, singleAddress bool, input identitybiz.RegisterAccountInput, browserToken string) (identitybiz.AccountSessionCredential, error) {
	if s.secrets == nil {
		return identitybiz.AccountSessionCredential{}, identityKeyRequired()
	}
	name := strings.TrimSpace(input.Name)
	if !configText(name, 120) {
		return identitybiz.AccountSessionCredential{}, invalid("invalid_account_name", "账号姓名不能为空，且不超过 120 个字符")
	}
	if input.Password != "" {
		if err := validatePassword(input.Password); err != nil {
			return identitybiz.AccountSessionCredential{}, err
		}
	}
	challenge, err := s.verifyChallenge(ctx, input.ChallengeID, input.Code, browserToken, identitybiz.VerificationPurposeRegister, nil, false)
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	var hash string
	if input.Password != "" {
		hash, err = hashPassword(ctx, input.Password)
		if err != nil {
			return identitybiz.AccountSessionCredential{}, err
		}
	}
	userID, err := platformid.NewUUIDv7()
	if err != nil {
		return identitybiz.AccountSessionCredential{}, err
	}
	var account identitybiz.AccountSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockOperatorContact(ctx, tx, challenge.kind, challenge.target); err != nil {
			return err
		}
		if err := consumeRegistrationChallengeTx(ctx, tx, challenge); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM account_contacts WHERE (kind,normalized_value)=($1,$2)
		)`, challenge.kind, challenge.target).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return contactTaken()
		}
		settings, err := loadPlatformSettingsForShareTx(ctx, tx, singleAddress)
		if err != nil {
			return err
		}
		if !settings.RegistrationOpen {
			invited, err := hasOpenValidInvitationTx(ctx, tx, challenge.target)
			if err != nil {
				return err
			}
			if !invited {
				return registrationClosed()
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (id,name,creation_source) VALUES ($1,$2,'self_registration')`,
			userID, name); err != nil {
			return err
		}
		var inserted bool
		err = tx.QueryRowContext(ctx, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
			VALUES ($1,$2,$3,statement_timestamp())
			ON CONFLICT (kind,normalized_value) DO NOTHING
			RETURNING true`, userID, challenge.kind, challenge.target).Scan(&inserted)
		if errors.Is(err, sql.ErrNoRows) {
			return contactTaken()
		}
		if err != nil {
			return err
		}
		if hash != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_passwords (user_id,password_hash,password_set_at)
				VALUES ($1,$2,statement_timestamp())`, userID, hash); err != nil {
				return err
			}
		}
		account, err = issueAccountSession(ctx, tx, userID, "code")
		return err
	})
	return account, err
}

func (s *Service) AccountContacts(ctx context.Context, raw string) ([]identitybiz.AccountContact, error) {
	if !validOpaqueCredential(raw, AccountSessionTokenPrefix) {
		return nil, invalidAccountSession()
	}
	var result []identitybiz.AccountContact
	digest := sha256.Sum256([]byte(raw))
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		session, err := scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL, digest[:]))
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT kind,normalized_value,verified_at
			FROM account_contacts WHERE user_id=$1 ORDER BY kind,normalized_value COLLATE "C"`, session.UserID)
		if err != nil {
			return err
		}
		result, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.AccountContact, error) {
			var contact identitybiz.AccountContact
			err := row.Scan(&contact.Kind, &contact.Value, &contact.VerifiedAt)
			contact.VerifiedAt = contact.VerifiedAt.UTC()
			return contact, err
		})
		return err
	})
	return result, err
}

// AddAccountContact attaches a verified contact to the caller's personal account
// after confirming a recent sign-in and a valid add_contact verification code.
func (s *Service) AddAccountContact(ctx context.Context, accountToken, challengeID, code, browserToken string) (identitybiz.AccountContact, error) {
	if s.secrets == nil {
		return identitybiz.AccountContact{}, identityKeyRequired()
	}
	userID, err := s.checkRecentAccountSession(ctx, accountToken)
	if err != nil {
		return identitybiz.AccountContact{}, err
	}
	challenge, err := s.verifyChallenge(ctx, challengeID, code, browserToken, identitybiz.VerificationPurposeAddContact, &userID, true)
	if err != nil {
		return identitybiz.AccountContact{}, err
	}
	var contact identitybiz.AccountContact
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockOperatorContact(ctx, tx, challenge.kind, challenge.target); err != nil {
			return err
		}
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return err
		}
		if err := requireAccountSession(ctx, tx, userID, accountToken, true); err != nil {
			return err
		}
		if err := consumeChallengeTx(ctx, tx, challenge, identitybiz.VerificationPurposeAddContact, userID, true); err != nil {
			return err
		}
		var verifiedAt time.Time
		err := tx.QueryRowContext(ctx, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
			VALUES ($1,$2,$3,statement_timestamp())
			ON CONFLICT (kind,normalized_value) DO NOTHING
			RETURNING verified_at`, userID, challenge.kind, challenge.target).Scan(&verifiedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return contactTaken()
		}
		if err != nil {
			return err
		}
		contact = identitybiz.AccountContact{
			Kind:       challenge.kind,
			Value:      challenge.target,
			VerifiedAt: verifiedAt.UTC(),
		}
		return nil
	})
	return contact, err
}

// DeleteAccountContact removes a contact from the caller's personal account
// while preserving at least one contact and requiring a recent sign-in.
func (s *Service) DeleteAccountContact(ctx context.Context, accountToken, kind, rawValue string) error {
	value, ok := identitybiz.NormalizeContact(kind, rawValue)
	if !ok {
		return invalidAccountContact()
	}
	userID, err := s.checkRecentAccountSession(ctx, accountToken)
	if err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockOperatorContact(ctx, tx, kind, value); err != nil {
			return err
		}
		if err := requireActiveUserAccount(ctx, tx, userID); err != nil {
			return err
		}
		if err := requireAccountSession(ctx, tx, userID, accountToken, true); err != nil {
			return err
		}
		var total int
		var present sql.NullBool
		if err := tx.QueryRowContext(ctx, `SELECT count(*), bool_or((kind,normalized_value)=($2,$3))
			FROM account_contacts WHERE user_id=$1`, userID, kind, value).Scan(&total, &present); err != nil {
			return err
		}
		if !present.Valid || !present.Bool {
			return accountContactNotFound()
		}
		if total <= 1 {
			return lastAccountContact()
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM account_contacts
			WHERE user_id=$1 AND (kind,normalized_value)=($2,$3)`, userID, kind, value)
		return err
	})
}

type claimedIdentityMessage struct {
	id            uuid.UUID
	target        string
	template      string
	payloadSealed []byte
	attempts      int
}

// DeliverNextIdentityMail sends one due sealed verification email and removes
// rows once delivered or expired. Without a sender or key it remains idle.
func (s *Service) DeliverNextIdentityMail(ctx context.Context, sender MailSender) (bool, error) {
	if sender == nil || s.secrets == nil {
		return false, nil
	}
	claimCtx, cancelClaim := jobrunner.AdmissionContext(ctx)
	defer cancelClaim()
	if _, err := s.tx.DB().ExecContext(claimCtx, `WITH expired AS (
		SELECT id FROM identity_messages
		WHERE expires_at<=statement_timestamp()
		AND (leased_until IS NULL OR leased_until<=statement_timestamp())
		ORDER BY expires_at,id LIMIT 100 FOR UPDATE SKIP LOCKED
	) DELETE FROM identity_messages USING expired WHERE identity_messages.id=expired.id`); err != nil {
		return false, err
	}

	leaseToken, err := platformid.NewUUIDv7()
	if err != nil {
		return false, err
	}
	var msg claimedIdentityMessage
	var found bool
	err = s.tx.ReadWrite(claimCtx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(claimCtx, `WITH due AS (
			SELECT id FROM identity_messages
			WHERE expires_at>statement_timestamp()
			AND next_attempt_at<=statement_timestamp()
			AND (leased_until IS NULL OR leased_until<=statement_timestamp())
			ORDER BY next_attempt_at,id LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE identity_messages m
		SET lease_token=$1,
			leased_until=LEAST(statement_timestamp()+interval '45 seconds',m.expires_at),
			attempts=m.attempts+1
		FROM due WHERE m.id=due.id
		RETURNING m.id,m.target,m.template,m.payload_sealed,m.attempts`, leaseToken).
			Scan(&msg.id, &msg.target, &msg.template, &msg.payloadSealed, &msg.attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	if err != nil || !found {
		return false, err
	}

	opened, err := s.secrets.open(identityMessageSealScope(msg.id), msg.payloadSealed)
	if err != nil {
		return true, errors.Join(errIdentityMailSealed, s.settleIdentityMailFailure(ctx, msg.id, leaseToken, msg.attempts))
	}
	var sendErr error
	switch msg.template {
	case verificationCodeTemplate:
		var payload sealedVerificationPayload
		if err := json.Unmarshal([]byte(opened), &payload); err != nil || payload.Template != msg.template || payload.Target != msg.target {
			return true, errors.Join(errIdentityMailSealed, s.settleIdentityMailFailure(ctx, msg.id, leaseToken, msg.attempts))
		}
		sendErr = sender.SendVerificationMail(ctx, payload.Target, payload.Purpose, payload.Code)
	case invitationMailTemplate:
		var payload sealedInvitationPayload
		if err := json.Unmarshal([]byte(opened), &payload); err != nil || payload.Template != msg.template || payload.Target != msg.target || payload.URL == "" {
			return true, errors.Join(errIdentityMailSealed, s.settleIdentityMailFailure(ctx, msg.id, leaseToken, msg.attempts))
		}
		sendErr = sender.SendInvitationMail(ctx, payload.Target, payload.OrganizationName, payload.InviterName, payload.URL)
	case emergencyAccessMailTemplate:
		var payload sealedEmergencyAccessPayload
		if err := json.Unmarshal([]byte(opened), &payload); err != nil || payload.Template != msg.template ||
			payload.Target != msg.target || payload.OrganizationName == "" || payload.ActorName == "" || payload.OccurredAt.IsZero() {
			return true, errors.Join(errIdentityMailSealed, s.settleIdentityMailFailure(ctx, msg.id, leaseToken, msg.attempts))
		}
		sendErr = sender.SendEmergencyAccessMail(ctx, payload.Target, payload.OrganizationName, payload.ActorName, payload.OccurredAt)
	default:
		return true, errors.Join(errIdentityMailSealed, s.settleIdentityMailFailure(ctx, msg.id, leaseToken, msg.attempts))
	}
	if sendErr != nil {
		return true, errors.Join(sendErr, s.settleIdentityMailFailure(ctx, msg.id, leaseToken, msg.attempts))
	}
	settleCtx, cancelSettle := jobrunner.SettlementContext(ctx)
	defer cancelSettle()
	_, err = s.tx.DB().ExecContext(settleCtx, `DELETE FROM identity_messages
		WHERE id=$1 AND lease_token=$2 AND leased_until>clock_timestamp()`, msg.id, leaseToken)
	return true, err
}

func (s *Service) queueEmergencyAccessMailsTx(ctx context.Context, tx *sql.Tx, tenantID, orgName, actorName string, occurredAt time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT c.normalized_value
		FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id,m.id)=(a.tenant_id,a.member_id)
		JOIN users u ON u.id=m.user_id
		JOIN account_contacts c ON c.user_id=u.id
		WHERE a.tenant_id=$1 AND a.role='owner'
			AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL
			AND u.status='active'
			AND c.kind='email' AND c.verified_at IS NOT NULL
		ORDER BY c.normalized_value`, tenantID)
	if err != nil {
		return err
	}
	targets, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var target string
		err := row.Scan(&target)
		return target, err
	})
	if err != nil {
		return err
	}
	for _, target := range targets {
		messageID, err := platformid.NewUUIDv7()
		if err != nil {
			return err
		}
		rawPayload, err := json.Marshal(sealedEmergencyAccessPayload{
			Template:         emergencyAccessMailTemplate,
			Target:           target,
			OrganizationName: orgName,
			ActorName:        actorName,
			OccurredAt:       occurredAt.UTC(),
		})
		if err != nil {
			return err
		}
		sealedPayload, err := s.secrets.seal(identityMessageSealScope(messageID), string(rawPayload))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity_messages
			(id,target,template,payload_sealed,next_attempt_at,created_at,expires_at)
			VALUES ($1,$2,$3,$4,statement_timestamp(),statement_timestamp(),statement_timestamp()+interval '24 hours')`,
			messageID, target, emergencyAccessMailTemplate, sealedPayload); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) settleIdentityMailFailure(attemptCtx context.Context, id, leaseToken uuid.UUID, attempts int) error {
	ctx, cancel := jobrunner.SettlementContext(attemptCtx)
	defer cancel()
	delay := jobrunner.RetryDelay(identityMailRetryBase, identityMailRetryLimit, max(0, attempts-1))
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		deleted, err := tx.ExecContext(ctx, `DELETE FROM identity_messages
			WHERE id=$1 AND lease_token=$2 AND leased_until>clock_timestamp()
			AND (expires_at<=statement_timestamp()
				OR statement_timestamp()+$3::bigint*interval '1 microsecond'>=expires_at)`,
			id, leaseToken, delay.Microseconds())
		if err != nil {
			return err
		}
		if count, err := deleted.RowsAffected(); err != nil || count != 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE identity_messages
			SET lease_token=NULL,leased_until=NULL,
				next_attempt_at=statement_timestamp()+$3::bigint*interval '1 microsecond'
			WHERE id=$1 AND lease_token=$2 AND leased_until>clock_timestamp()`, id, leaseToken, delay.Microseconds())
		return err
	})
}
