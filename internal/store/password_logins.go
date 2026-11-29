package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const PasswordSetupTokenPrefix = "ones_setup_"

// OWASP's Argon2id baseline. The parameters travel inside each hash, so raising them later
// leaves stored passwords verifiable.
var passwordHashParams = &argon2id.Params{Memory: 46 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}

var loginPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._@+-]{2,253}$`)

// An unknown login is verified against this hash so its response takes as long as a wrong password.
var absentLoginHash = sync.OnceValue(func() string {
	hash, err := argon2id.CreateHash(newOpaqueCredential(""), passwordHashParams)
	if err != nil {
		panic(err)
	}
	return hash
})

type PasswordLoginInput struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	TenantID string `json:"tenantId"`
}

// PasswordSetup is a one-time link an administrator hands to a member to choose a password.
type PasswordSetup struct {
	MemberID  string    `json:"memberId"`
	Login     string    `json:"login"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// PasswordSetupInvitation is what the holder of a setup link sees before choosing a password.
type PasswordSetupInvitation struct {
	TenantName string    `json:"tenantName"`
	MemberName string    `json:"memberName"`
	Login      string    `json:"login"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

func invalidLogin() error {
	return invalid("invalid_login", "登录名须为 3 至 254 位小写字母、数字或 . _ @ + -，并以字母或数字开头")
}

func invalidLoginCredentials() error {
	return &Error{Code: "invalid_login_credentials", Message: "登录名或密码不正确", Status: 401}
}

func invalidPasswordSetup() error {
	return &Error{Code: "invalid_password_setup", Message: "密码设置链接无效、已使用或已过期", Status: 404}
}

func normalizeLogin(raw string) (string, bool) {
	login := strings.ToLower(strings.TrimSpace(raw))
	return login, loginPattern.MatchString(login)
}

func validatePassword(password string) error {
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < 10 || len(password) > 256 {
		return invalid("invalid_password", "密码须为 10 至 256 个字符")
	}
	return nil
}

// setPasswordLogin names the account's local login; renaming keeps the password already set.
func setPasswordLogin(ctx context.Context, tx *sql.Tx, userID uuid.UUID, login string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO user_password_logins (user_id, login) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET login = excluded.login`, userID, login)
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "user_password_logins_login_key" {
		return conflict("login_taken", "该登录名已被使用")
	}
	return err
}

// A tenant administrator may manage the password of an account only while every membership of
// that account lies in their own tenant; otherwise a reset would reach into another organization.
func requireAccountWithinTenant(ctx context.Context, tx *sql.Tx, tenantID string, userID uuid.UUID) error {
	var elsewhere bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members WHERE user_id = $1 AND tenant_id <> $2)`,
		userID, tenantID).Scan(&elsewhere); err != nil {
		return err
	}
	if elsewhere {
		return conflict("account_spans_tenants", "该账号同时属于其他组织，密码只能由账号本人修改")
	}
	return nil
}

// SetTenantMemberLogin names a person's local login. A new login has no password until a setup link is used.
func (s *Store) SetTenantMemberLogin(ctx context.Context, actor Principal, memberID, rawLogin string) (TenantMember, error) {
	login, ok := normalizeLogin(rawLogin)
	if !ok {
		return TenantMember{}, invalidLogin()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantMember{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return TenantMember{}, err
	}
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return TenantMember{}, err
	}
	userID, _, err := passwordLoginMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return TenantMember{}, err
	}
	if err := requireAccountWithinTenant(ctx, tx, actor.TenantID, userID); err != nil {
		return TenantMember{}, err
	}
	if err := setPasswordLogin(ctx, tx, userID, login); err != nil {
		return TenantMember{}, err
	}
	member, err := loadTenantDirectoryMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return TenantMember{}, err
	}
	return member, tx.Commit()
}

func passwordLoginMember(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (uuid.UUID, TenantMember, error) {
	member, err := loadTenantDirectoryMember(ctx, tx, tenantID, memberID)
	if err != nil {
		return uuid.Nil, TenantMember{}, err
	}
	if member.Kind != MemberKindHuman {
		return uuid.Nil, TenantMember{}, conflict("member_has_no_account", "智能体成员没有登录账号")
	}
	if !member.Active {
		return uuid.Nil, TenantMember{}, conflict("tenant_member_inactive", "该成员已停用")
	}
	var userID uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, $2) FOR NO KEY UPDATE`,
		tenantID, memberID).Scan(&userID)
	if err == nil {
		err = requireActiveUserAccount(ctx, tx, userID)
	}
	return userID, member, err
}

// Lock the member before its account, in the same order as both session issuers.
func lockPasswordSessionAccount(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM tenant_members
		WHERE (tenant_id, id, user_id) = ($1, $2, $3) AND disabled_at IS NULL FOR NO KEY UPDATE`,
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

// The caller holds this lock through credential changes or attaching a tenant membership.
func lockUserAccount(ctx context.Context, tx *sql.Tx, userID uuid.UUID) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT status = 'active' FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return active, err
}

// IssuePasswordSetup replaces any outstanding link, so only the newest one can set the password.
func (s *Store) IssuePasswordSetup(ctx context.Context, actor Principal, memberID string) (PasswordSetup, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PasswordSetup{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return PasswordSetup{}, err
	}
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return PasswordSetup{}, err
	}
	userID, member, err := passwordLoginMember(ctx, tx, actor.TenantID, memberID)
	if err != nil {
		return PasswordSetup{}, err
	}
	if member.Login == nil {
		return PasswordSetup{}, conflict("member_login_required", "请先为该成员指定登录名")
	}
	if err := requireAccountWithinTenant(ctx, tx, actor.TenantID, userID); err != nil {
		return PasswordSetup{}, err
	}
	setup, err := issuePasswordSetup(ctx, tx, userID, actor.TenantID, memberID, actor.MemberID)
	if err != nil {
		return PasswordSetup{}, err
	}
	setup.Login = *member.Login
	return setup, tx.Commit()
}

// An empty issuer records a link issued by the operator rather than by an administrator.
func issuePasswordSetup(ctx context.Context, tx *sql.Tx, userID uuid.UUID, tenantID, memberID, issuerMemberID string) (PasswordSetup, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE user_password_setups SET revoked_at = clock_timestamp()
		WHERE user_id = $1 AND consumed_at IS NULL AND revoked_at IS NULL`, userID); err != nil {
		return PasswordSetup{}, err
	}
	setup := PasswordSetup{MemberID: memberID, Token: newOpaqueCredential(PasswordSetupTokenPrefix)}
	digest := sha256.Sum256([]byte(setup.Token))
	err := tx.QueryRowContext(ctx, `INSERT INTO user_password_setups (digest, user_id, tenant_id, member_id, issued_by_member_id, expires_at)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), clock_timestamp() + interval '72 hours') RETURNING expires_at`,
		digest[:], userID, tenantID, memberID, issuerMemberID).Scan(&setup.ExpiresAt)
	setup.ExpiresAt = setup.ExpiresAt.UTC()
	return setup, err
}

const openPasswordSetupSQL = `setup.digest = $1 AND setup.consumed_at IS NULL AND setup.revoked_at IS NULL
	AND setup.expires_at > clock_timestamp()`

const passwordSetupAuthoritySQL = `(setup.issued_by_member_id IS NULL OR (
	NOT EXISTS (SELECT 1 FROM tenant_members other WHERE other.user_id = setup.user_id AND other.tenant_id <> setup.tenant_id)
	AND EXISTS (SELECT 1 FROM tenant_admins admin
		JOIN tenant_members issuer ON (issuer.tenant_id, issuer.id) = (admin.tenant_id, admin.member_id)
		LEFT JOIN users account ON account.id = issuer.user_id
		WHERE (admin.tenant_id, admin.member_id) = (setup.tenant_id, setup.issued_by_member_id)
		AND issuer.disabled_at IS NULL AND (issuer.user_id IS NULL OR account.status = 'active'))))`

func (s *Store) PasswordSetupInvitation(ctx context.Context, token string) (PasswordSetupInvitation, error) {
	if !validOpaqueCredential(token, PasswordSetupTokenPrefix) {
		return PasswordSetupInvitation{}, invalidPasswordSetup()
	}
	digest := sha256.Sum256([]byte(token))
	var invitation PasswordSetupInvitation
	err := s.db.QueryRowContext(ctx, `SELECT tenant.name, COALESCE(member.name, account.nickname, account.name), login.login, setup.expires_at
		FROM user_password_setups setup
		JOIN user_password_logins login ON login.user_id = setup.user_id
		JOIN users account ON account.id = setup.user_id
		JOIN tenant_members member ON (member.tenant_id, member.id) = (setup.tenant_id, setup.member_id)
		JOIN tenants tenant ON tenant.id = setup.tenant_id
		WHERE `+openPasswordSetupSQL+` AND `+passwordSetupAuthoritySQL+`
		AND member.user_id = setup.user_id AND member.disabled_at IS NULL AND account.status = 'active'`, digest[:]).
		Scan(&invitation.TenantName, &invitation.MemberName, &invitation.Login, &invitation.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PasswordSetupInvitation{}, invalidPasswordSetup()
	}
	invitation.ExpiresAt = invitation.ExpiresAt.UTC()
	return invitation, err
}

// CompletePasswordSetup sets the password, ends every earlier session of the account and signs the holder in.
func (s *Store) CompletePasswordSetup(ctx context.Context, token, password string) (MemberSessionCredential, error) {
	if !validOpaqueCredential(token, PasswordSetupTokenPrefix) {
		return MemberSessionCredential{}, invalidPasswordSetup()
	}
	if err := validatePassword(password); err != nil {
		return MemberSessionCredential{}, err
	}
	hash, err := argon2id.CreateHash(password, passwordHashParams)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	digest := sha256.Sum256([]byte(token))
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return MemberSessionCredential{}, err
	}
	defer tx.Rollback()
	var userID uuid.UUID
	var tenantID, memberID string
	var issuerID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT user_id, tenant_id, member_id, issued_by_member_id FROM user_password_setups setup
		WHERE `+openPasswordSetupSQL, digest[:]).Scan(&userID, &tenantID, &memberID, &issuerID)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSessionCredential{}, invalidPasswordSetup()
	}
	if err != nil {
		return MemberSessionCredential{}, err
	}
	if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
		return MemberSessionCredential{}, hidePasswordSetupScope(err)
	}
	if err := lockPasswordSessionAccount(ctx, tx, tenantID, memberID, userID); err != nil {
		return MemberSessionCredential{}, hidePasswordSetupScope(err)
	}
	if issuerID.Valid {
		// The account lock also serializes attaching a membership in another tenant.
		if err := requireAccountWithinTenant(ctx, tx, tenantID, userID); err != nil {
			return MemberSessionCredential{}, hidePasswordSetupScope(err)
		}
		if err := lockPasswordSetupIssuer(ctx, tx, tenantID, issuerID.String); err != nil {
			return MemberSessionCredential{}, err
		}
	}
	var consumed bool
	err = tx.QueryRowContext(ctx, `UPDATE user_password_setups setup SET consumed_at = clock_timestamp()
		WHERE `+openPasswordSetupSQL+` AND `+passwordSetupAuthoritySQL+` RETURNING true`, digest[:]).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberSessionCredential{}, invalidPasswordSetup()
	}
	if err != nil {
		return MemberSessionCredential{}, err
	}
	if err := storePasswordHash(ctx, tx, userID, hash, nil); err != nil {
		return MemberSessionCredential{}, err
	}
	credential, err := issuePasswordSession(ctx, tx, tenantID, memberID)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	return credential, tx.Commit()
}

func hidePasswordSetupScope(err error) error {
	var domain *Error
	if errors.As(err, &domain) {
		return invalidPasswordSetup()
	}
	return err
}

func lockPasswordSetupIssuer(ctx context.Context, tx *sql.Tx, tenantID, issuerID string) error {
	var userID uuid.NullUUID
	err := tx.QueryRowContext(ctx, `SELECT issuer.user_id FROM tenant_admins admin
		JOIN tenant_members issuer ON (issuer.tenant_id, issuer.id) = (admin.tenant_id, admin.member_id)
		WHERE (admin.tenant_id, admin.member_id) = ($1, $2) AND issuer.disabled_at IS NULL FOR SHARE OF admin, issuer`,
		tenantID, issuerID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidPasswordSetup()
	}
	if err != nil || !userID.Valid {
		return err
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT status = 'active' FROM users WHERE id = $1 FOR SHARE`, userID.UUID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !active {
		return invalidPasswordSetup()
	}
	return err
}

// storePasswordHash revokes the account's sessions, sparing only the one that requested the change.
func storePasswordHash(ctx context.Context, tx *sql.Tx, userID uuid.UUID, hash string, keepSessionDigest []byte) error {
	if _, err := tx.ExecContext(ctx, `UPDATE user_password_logins
		SET password_hash = $2, password_set_at = clock_timestamp(), failed_attempts = 0, locked_until = NULL
		WHERE user_id = $1`, userID, hash); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE member_sessions session SET revoked_at = clock_timestamp()
		FROM tenant_members member
		WHERE member.user_id = $1 AND (session.tenant_id, session.member_id) = (member.tenant_id, member.id)
		AND session.revoked_at IS NULL AND session.digest IS DISTINCT FROM $2`, userID, keepSessionDigest)
	return err
}

// PasswordLogin signs a person in to their only active membership, or to the named tenant when they have several.
func (s *Store) PasswordLogin(ctx context.Context, input PasswordLoginInput) (MemberSessionCredential, error) {
	login, ok := normalizeLogin(input.Login)
	if !ok || input.Password == "" || len(input.Password) > 256 {
		return MemberSessionCredential{}, invalidLoginCredentials()
	}
	var userID uuid.UUID
	var stored sql.NullString
	var locked bool
	err := s.db.QueryRowContext(ctx, `SELECT user_id, password_hash, COALESCE(locked_until > clock_timestamp(), false)
		FROM user_password_logins WHERE login = $1`, login).Scan(&userID, &stored, &locked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return MemberSessionCredential{}, err
	}
	if locked {
		return MemberSessionCredential{}, &Error{Code: "login_temporarily_locked", Message: "连续输错密码次数过多，请稍后再试", Status: 429}
	}
	hash := stored.String
	if !stored.Valid {
		hash = absentLoginHash()
	}
	matches, err := argon2id.ComparePasswordAndHash(input.Password, hash)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	if !stored.Valid {
		return MemberSessionCredential{}, invalidLoginCredentials()
	}
	if !matches {
		// The fifth consecutive failure locks the login for one minute, doubling up to fifteen.
		_, err := s.db.ExecContext(ctx, `UPDATE user_password_logins SET failed_attempts = failed_attempts + 1,
			locked_until = CASE WHEN failed_attempts >= 4 THEN clock_timestamp()
				+ LEAST(interval '1 minute' * power(2, LEAST(failed_attempts - 4, 4)), interval '15 minutes') END
			WHERE user_id = $1 AND password_hash = $2`, userID, hash)
		if err != nil {
			return MemberSessionCredential{}, err
		}
		return MemberSessionCredential{}, invalidLoginCredentials()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	defer tx.Rollback()
	type membership struct{ tenantID, memberID string }
	memberships, err := queryRows(ctx, tx, func(row scanner) (membership, error) {
		var item membership
		err := row.Scan(&item.tenantID, &item.memberID)
		return item, err
	}, `SELECT m.tenant_id, m.id FROM tenant_members m
		WHERE m.user_id = $1 AND m.disabled_at IS NULL AND ($2 = '' OR m.tenant_id = $2)
		ORDER BY m.tenant_id LIMIT 2`, userID, input.TenantID)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	switch len(memberships) {
	case 0:
		return MemberSessionCredential{}, memberIdentityNotBound()
	case 1:
	default:
		return MemberSessionCredential{}, conflict("tenant_selection_required", "该账号属于多个组织，请指定要登录的组织")
	}
	if err := lockPasswordSessionAccount(ctx, tx, memberships[0].tenantID, memberships[0].memberID, userID); err != nil {
		return MemberSessionCredential{}, err
	}
	// A login renamed or password replaced since verification no longer grants access.
	result, err := tx.ExecContext(ctx, `UPDATE user_password_logins SET failed_attempts = 0, locked_until = NULL
		WHERE user_id = $1 AND password_hash = $2 AND login = $3 AND (locked_until IS NULL OR locked_until <= clock_timestamp())`, userID, hash, login)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	if current, err := result.RowsAffected(); err != nil {
		return MemberSessionCredential{}, err
	} else if current == 0 {
		return MemberSessionCredential{}, invalidLoginCredentials()
	}
	credential, err := issuePasswordSession(ctx, tx, memberships[0].tenantID, memberships[0].memberID)
	if err != nil {
		return MemberSessionCredential{}, err
	}
	return credential, tx.Commit()
}

// ChangePassword lets a signed-in person replace their own password and ends their other sessions.
func (s *Store) ChangePassword(ctx context.Context, actor Principal, sessionToken, current, replacement string) error {
	if actor.IsApplication() || actor.MemberID == "" {
		return applicationOperationForbidden()
	}
	if err := validatePassword(replacement); err != nil {
		return err
	}
	var userID uuid.UUID
	var stored sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT login.user_id, login.password_hash FROM tenant_members m
		JOIN user_password_logins login ON login.user_id = m.user_id
		WHERE (m.tenant_id, m.id) = ($1, $2)`, actor.TenantID, actor.MemberID).Scan(&userID, &stored)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !stored.Valid {
		return conflict("password_login_not_configured", "当前账号没有本地登录密码")
	}
	if err != nil {
		return err
	}
	if len(current) > 256 {
		current = ""
	}
	matches, err := argon2id.ComparePasswordAndHash(current, stored.String)
	if err != nil {
		return err
	}
	if !matches {
		return &Error{Code: "invalid_current_password", Message: "当前密码不正确", Status: 403}
	}
	hash, err := argon2id.CreateHash(replacement, passwordHashParams)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockPasswordSessionAccount(ctx, tx, actor.TenantID, actor.MemberID, userID); err != nil {
		return err
	}
	var unchanged bool
	if err := tx.QueryRowContext(ctx, `SELECT password_hash = $2 FROM user_password_logins WHERE user_id = $1 FOR UPDATE`,
		userID, stored.String).Scan(&unchanged); err != nil {
		return err
	}
	if !unchanged {
		return &Error{Code: "invalid_current_password", Message: "当前密码不正确", Status: 403}
	}
	digest := sha256.Sum256([]byte(sessionToken))
	if err := storePasswordHash(ctx, tx, userID, hash, digest[:]); err != nil {
		return err
	}
	return tx.Commit()
}
