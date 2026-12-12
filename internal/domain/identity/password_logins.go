package identity

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/platform/errs"
)

var passwordHashParams = &argon2id.Params{Memory: 46 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}

var (
	managedLoginPattern = regexp.MustCompile(`^[a-z][a-z0-9._+-]{2,253}$`)
	emailLoginPattern   = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)
	phoneLoginPattern   = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)
	dummyPasswordHash   = sync.OnceValue(func() string {
		hash, err := argon2id.CreateHash(newOpaqueCredential(""), passwordHashParams)
		if err != nil {
			panic(err)
		}
		return hash
	})
)

type PasswordLoginInput struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type loginIdentifier struct {
	kind, value string
}

func invalidLogin() error {
	return errs.Invalid("invalid_login", "托管登录名须为 3 至 254 位字母、数字或 . _ + -，并以字母开头")
}

func invalidLoginCredentials() error {
	return errs.Unauthorized("invalid_login_credentials", "登录标识或密码不正确")
}

func normalizeLogin(raw string) (string, bool) {
	login := strings.ToLower(strings.TrimSpace(raw))
	return login, managedLoginPattern.MatchString(login)
}

func normalizeContact(kind, raw string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch kind {
	case "email":
		return value, len(value) <= 254 && emailLoginPattern.MatchString(value)
	case "phone":
		return value, phoneLoginPattern.MatchString(value)
	default:
		return "", false
	}
}

func classifyLogin(raw string) loginIdentifier {
	if contact, ok := normalizeContact("email", raw); ok {
		return loginIdentifier{"email", contact}
	}
	if contact, ok := normalizeContact("phone", raw); ok {
		return loginIdentifier{"phone", contact}
	}
	if login, ok := normalizeLogin(raw); ok {
		return loginIdentifier{"managed", login}
	}
	return loginIdentifier{}
}

// PasswordRateLimitKey namespaces managed logins while sharing personal
// identifier buckets across all organization and account entry points.
func PasswordRateLimitKey(tenantID, raw string) string {
	login := classifyLogin(raw)
	if login.kind == "managed" {
		return "managed:" + tenantID + ":" + login.value
	}
	if login.kind == "" {
		return "invalid"
	}
	return login.kind + ":" + login.value
}

func validatePassword(password string) error {
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < 10 || len(password) > 256 {
		return errs.Invalid("invalid_password", "密码须为 10 至 256 个字符")
	}
	return nil
}

func setManagedLogin(ctx context.Context, tx *sql.Tx, tenantID string, userID uuid.UUID, login string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO managed_logins (tenant_id,user_id,login) VALUES ($1,$2,$3)
		ON CONFLICT (user_id) DO UPDATE SET login=excluded.login`, tenantID, userID, login)
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "managed_logins_pkey" {
		return errs.Conflict("login_taken", "该登录名已被使用")
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO account_passwords (user_id) VALUES ($1) ON CONFLICT DO NOTHING`, userID)
	return err
}

type passwordCandidate struct {
	id     uuid.UUID
	hash   sql.NullString
	locked bool
}

func loadPasswordCandidate(ctx context.Context, q tenantMemberLookup, tenantID string, login loginIdentifier) (passwordCandidate, error) {
	var candidate passwordCandidate
	var err error
	switch login.kind {
	case "managed":
		if tenantID == "" {
			return candidate, nil
		}
		err = q.QueryRowContext(ctx, `SELECT u.id,p.password_hash,COALESCE(p.locked_until>statement_timestamp(),false)
			FROM managed_logins l JOIN users u ON (u.id,u.managed_by_tenant_id)=(l.user_id,l.tenant_id)
			JOIN account_passwords p ON p.user_id=u.id
			WHERE (l.tenant_id,l.login)=($1,$2) AND u.status='active'`, tenantID, login.value).
			Scan(&candidate.id, &candidate.hash, &candidate.locked)
	case "email", "phone":
		err = q.QueryRowContext(ctx, `SELECT u.id,p.password_hash,COALESCE(p.locked_until>statement_timestamp(),false)
			FROM account_contacts c JOIN users u ON u.id=c.user_id JOIN account_passwords p ON p.user_id=u.id
			WHERE (c.kind,c.normalized_value)=($1,$2) AND c.verified_at IS NOT NULL
			AND u.status='active' AND u.managed_by_tenant_id IS NULL`, login.kind, login.value).
			Scan(&candidate.id, &candidate.hash, &candidate.locked)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return passwordCandidate{}, nil
	}
	return candidate, err
}

func (s *Service) verifyLogin(ctx context.Context, tenantID string, input PasswordLoginInput) (loginIdentifier, passwordCandidate, error) {
	login := classifyLogin(input.Login)
	if input.Password == "" || len(input.Password) > 256 {
		return login, passwordCandidate{}, invalidLoginCredentials()
	}
	candidate, err := loadPasswordCandidate(ctx, s.tx.DB(), tenantID, login)
	if err != nil {
		return login, passwordCandidate{}, err
	}
	hash := ""
	if candidate.hash.Valid && !candidate.locked {
		hash = candidate.hash.String
	}
	matches, err := verifyPasswordHash(ctx, input.Password, hash)
	if err != nil {
		return login, passwordCandidate{}, err
	}
	if !matches {
		// The empty hash cannot match an account password. This keeps the
		// failure round trip the same for missing, locked and active logins.
		if err := s.recordPasswordFailure(ctx, candidate.id, hash); err != nil {
			return login, passwordCandidate{}, err
		}
		return login, passwordCandidate{}, invalidLoginCredentials()
	}
	return login, candidate, nil
}

func (s *Service) recordPasswordFailure(ctx context.Context, userID uuid.UUID, hash string) error {
	_, err := s.tx.DB().ExecContext(ctx, `UPDATE account_passwords SET failed_attempts=failed_attempts+1,
		locked_until=CASE WHEN failed_attempts>=4 THEN clock_timestamp()
			+LEAST(interval '1 minute'*power(2,LEAST(failed_attempts-4,4)),interval '15 minutes') END
		WHERE user_id=$1 AND password_hash=$2`, userID, hash)
	return err
}

func finishPasswordVerification(ctx context.Context, tx *sql.Tx, tenantID string, login loginIdentifier, proof passwordCandidate) error {
	// Re-read the identifier after the account has been locked. Credential
	// writes and administrator-issued resets take the same account lock.
	candidate, err := loadPasswordCandidate(ctx, tx, tenantID, login)
	if err != nil {
		return err
	}
	if candidate.id != proof.id || !candidate.hash.Valid || candidate.hash.String != proof.hash.String || candidate.locked {
		return invalidLoginCredentials()
	}
	changed, err := tx.ExecContext(ctx, `UPDATE account_passwords SET failed_attempts=0,locked_until=NULL
		WHERE user_id=$1 AND password_hash=$2 AND (locked_until IS NULL OR locked_until<=statement_timestamp())`,
		proof.id, proof.hash.String)
	if err != nil {
		return err
	}
	count, err := changed.RowsAffected()
	if err == nil && count != 1 {
		return invalidLoginCredentials()
	}
	return err
}

func lockMemberForAccount(ctx context.Context, tx *sql.Tx, tenantID string, userID uuid.UUID) (string, error) {
	var memberID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM tenant_members
		WHERE (tenant_id,user_id)=($1,$2) AND disabled_at IS NULL AND left_at IS NULL FOR NO KEY UPDATE`,
		tenantID, userID).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return memberID, err
}

func lockPasswordSessionAccount(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM tenant_members
		WHERE (tenant_id,id,user_id)=($1,$2,$3) AND disabled_at IS NULL AND left_at IS NULL FOR NO KEY UPDATE`,
		tenantID, memberID, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return memberIdentityNotBound()
	}
	if err != nil {
		return err
	}
	return requireActiveUserAccount(ctx, tx, userID)
}

func requireActiveUserAccount(ctx context.Context, tx *sql.Tx, userID uuid.UUID) error {
	active, err := lockUserAccount(ctx, tx, userID)
	if err == nil && !active {
		return memberIdentityNotBound()
	}
	return err
}

func lockUserAccount(ctx context.Context, tx *sql.Tx, userID uuid.UUID) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT status='active' FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return active, err
}

func (s *Service) PasswordLogin(ctx context.Context, tenantID string, input PasswordLoginInput) (MemberSessionCredential, error) {
	if tenantID == "" {
		return MemberSessionCredential{}, invalidLoginCredentials()
	}
	login, proof, err := s.verifyLogin(ctx, tenantID, input)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	var result MemberSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
			return err
		}
		memberID, err := lockMemberForAccount(ctx, tx, tenantID, proof.id)
		if err != nil {
			return err
		}
		if memberID == "" {
			return invalidLoginCredentials()
		}
		active, err := lockUserAccount(ctx, tx, proof.id)
		if err != nil {
			return err
		}
		if !active {
			return invalidLoginCredentials()
		}
		if err := finishPasswordVerification(ctx, tx, tenantID, login, proof); err != nil {
			return err
		}
		result, err = issueMemberSession(ctx, tx, tenantID, memberID, proof.id, "password", nil)
		return err
	})
	return result, err
}

func (s *Service) AccountPasswordLogin(ctx context.Context, memberTenantID string, input PasswordLoginInput) (AccountSessionCredential, *MemberSessionCredential, error) {
	login, proof, err := s.verifyLogin(ctx, "", input)
	if err != nil {
		return AccountSessionCredential{}, nil, err
	}
	var account AccountSessionCredential
	var member *MemberSessionCredential
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var memberID string
		if memberTenantID != "" {
			if err := lockTenantDirectory(ctx, tx, memberTenantID, false); err != nil {
				return err
			}
			memberID, err = lockMemberForAccount(ctx, tx, memberTenantID, proof.id)
			if err != nil {
				return err
			}
		}
		active, err := lockUserAccount(ctx, tx, proof.id)
		if err != nil {
			return err
		}
		if !active {
			return invalidLoginCredentials()
		}
		if err := finishPasswordVerification(ctx, tx, "", login, proof); err != nil {
			return err
		}
		account, err = issueAccountSession(ctx, tx, proof.id, "password")
		if err != nil || memberID == "" {
			return err
		}
		credential, err := issueMemberSession(ctx, tx, memberTenantID, memberID, proof.id, "password",
			&memberSessionOrigin{digestAccountSession(account.Token), account.AuthenticatedAt, account.ExpiresAt})
		if err != nil {
			return err
		}
		member = &credential
		return nil
	})
	return account, member, err
}
