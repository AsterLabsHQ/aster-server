package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"ones.local/backend/internal/authz"
)

const MemberAccessTokenPrefix = "ones_pat_"

// MemberAccessToken lets a member act through the API without a browser session. It is the only
// credential an agent has. Rows are kept after revocation as the record of who issued what.
type MemberAccessToken struct {
	ID         string     `json:"id"`
	MemberID   string     `json:"memberId"`
	Name       string     `json:"name"`
	IssuedBy   string     `json:"issuedBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	RevokedAt  *time.Time `json:"revokedAt"`
}

// IssuedMemberAccessToken carries the secret, which is shown once and never stored.
type IssuedMemberAccessToken struct {
	MemberAccessToken
	Token string `json:"token"`
}

type IssueMemberAccessTokenInput struct {
	Name string `json:"name"`
	// ExpiresInDays is nil for a token that stays valid until revoked.
	ExpiresInDays *int `json:"expiresInDays"`
}

func invalidMemberAccessToken() error {
	return &Error{Code: "invalid_member_access_token", Message: "成员访问令牌无效、已撤销或已过期", Status: 401}
}

const memberAccessTokenColumns = `id, member_id, name, issued_by_member_id, created_at, expires_at, last_used_at, revoked_at`

func scanMemberAccessToken(row scanner) (MemberAccessToken, error) {
	var token MemberAccessToken
	if err := row.Scan(&token.ID, &token.MemberID, &token.Name, &token.IssuedBy, &token.CreatedAt,
		&token.ExpiresAt, &token.LastUsedAt, &token.RevokedAt); err != nil {
		return MemberAccessToken{}, err
	}
	token.CreatedAt = token.CreatedAt.UTC()
	for _, value := range []**time.Time{&token.ExpiresAt, &token.LastUsedAt, &token.RevokedAt} {
		if *value != nil {
			utc := (*value).UTC()
			*value = &utc
		}
	}
	return token, nil
}

type memberAccessTokenAction uint8

const (
	memberAccessTokenList memberAccessTokenAction = iota
	memberAccessTokenIssue
	memberAccessTokenRevoke
)

// Active members may see and revoke their own tokens. Active tenant administrators may also manage another member's tokens.
// Issuing is narrower: a person's token is created only by that person, so an administrator can never
// mint a credential that acts as someone else, while an agent's token is created only by an administrator.
func authorizeMemberAccessTokens(ctx context.Context, tx *sql.Tx, actor Principal, memberID string, action memberAccessTokenAction) error {
	subject, err := actor.AuthorizationSubject()
	if err != nil || subject.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID, memberAccessTokenManagePermission)
	if err != nil {
		return err
	}
	if action != memberAccessTokenList {
		// Serialize writes with tenant member deactivation before locking the linked
		// account or touching a credential row.
		if err := lockTenantDirectory(ctx, scope.Transaction(), scope.TenantID(), false); err != nil {
			return err
		}
		if err := lockMemberAccessTokenActorAccount(ctx, scope); err != nil {
			return err
		}
	}
	self := scope.Subject().MemberID() == memberID
	if self {
		if err := requireTenantMember(ctx, scope.Transaction(), actor); err != nil {
			return err
		}
	} else if err := requireTenantAdmin(ctx, scope.Transaction(), actor); err != nil {
		return err
	}
	var kind string
	var active bool
	err = scope.Transaction().QueryRowContext(ctx, `SELECT kind, disabled_at IS NULL FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
		scope.TenantID(), memberID).Scan(&kind, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	if err != nil || action != memberAccessTokenIssue {
		return err
	}
	switch {
	case !active:
		return conflict("tenant_member_inactive", "该成员已停用")
	case kind == MemberKindHuman && !self:
		return &Error{Code: "member_token_self_service_only", Message: "个人访问令牌只能由成员本人创建", Status: 403}
	case kind == MemberKindAgent && self:
		return &Error{Code: "agent_token_admin_only", Message: "智能体的访问令牌由租户管理员签发", Status: 403}
	}
	return nil
}

// A global account suspension updates the account before revoking its credentials.
// Lock the current caller's account in that same order, then verify its live status.
func lockMemberAccessTokenActorAccount(ctx context.Context, scope authz.Context) error {
	var id uuid.UUID
	err := scope.Transaction().QueryRowContext(ctx, `SELECT account.id
		FROM tenant_members member JOIN users account ON account.id = member.user_id
		WHERE (member.tenant_id, member.id) = ($1, $2) FOR NO KEY UPDATE OF account`,
		scope.TenantID(), scope.Subject().MemberID()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (s *Store) IssueMemberAccessToken(ctx context.Context, actor Principal, memberID string, input IssueMemberAccessTokenInput) (IssuedMemberAccessToken, error) {
	name := strings.TrimSpace(input.Name)
	if !configText(name, 80) {
		return IssuedMemberAccessToken{}, invalid("invalid_member_access_token_name", "令牌名称须为 1 至 80 字")
	}
	if input.ExpiresInDays != nil && (*input.ExpiresInDays < 1 || *input.ExpiresInDays > 366) {
		return IssuedMemberAccessToken{}, invalid("invalid_member_access_token_expiry", "有效期须为 1 至 366 天")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return IssuedMemberAccessToken{}, err
	}
	defer tx.Rollback()
	if err := authorizeMemberAccessTokens(ctx, tx, actor, memberID, memberAccessTokenIssue); err != nil {
		return IssuedMemberAccessToken{}, err
	}
	var accountID uuid.NullUUID
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
		actor.TenantID, memberID).Scan(&accountID); err != nil {
		return IssuedMemberAccessToken{}, err
	}
	if accountID.Valid {
		if err := requireActiveUserAccount(ctx, tx, accountID.UUID); err != nil {
			return IssuedMemberAccessToken{}, err
		}
	}
	id, err := newSystemUUID()
	if err != nil {
		return IssuedMemberAccessToken{}, err
	}
	issued := IssuedMemberAccessToken{Token: newOpaqueCredential(MemberAccessTokenPrefix)}
	digest := sha256.Sum256([]byte(issued.Token))
	issued.MemberAccessToken, err = scanMemberAccessToken(tx.QueryRowContext(ctx, `INSERT INTO member_access_tokens
		(id, tenant_id, member_id, name, digest, issued_by_member_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp() + make_interval(days => $7::integer))
		RETURNING `+memberAccessTokenColumns, id, actor.TenantID, memberID, name, digest[:], actor.MemberID, input.ExpiresInDays))
	if err != nil {
		return IssuedMemberAccessToken{}, err
	}
	return issued, tx.Commit()
}

func (s *Store) MemberAccessTokens(ctx context.Context, actor Principal, memberID string) ([]MemberAccessToken, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authorizeMemberAccessTokens(ctx, tx, actor, memberID, memberAccessTokenList); err != nil {
		return nil, err
	}
	tokens, err := queryRows(ctx, tx, scanMemberAccessToken, `SELECT `+memberAccessTokenColumns+` FROM member_access_tokens
		WHERE (tenant_id, member_id) = ($1, $2) ORDER BY created_at DESC, id DESC`, actor.TenantID, memberID)
	if err != nil {
		return nil, err
	}
	return tokens, tx.Commit()
}

func (s *Store) RevokeMemberAccessToken(ctx context.Context, actor Principal, memberID, tokenID string) error {
	notFound := missing("member_access_token_not_found", "成员访问令牌不存在或无法访问")
	id, err := uuid.Parse(tokenID)
	if err != nil {
		return notFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authorizeMemberAccessTokens(ctx, tx, actor, memberID, memberAccessTokenRevoke); err != nil {
		return err
	}
	var found bool
	err = tx.QueryRowContext(ctx, `UPDATE member_access_tokens SET revoked_at = COALESCE(revoked_at, clock_timestamp())
		WHERE (tenant_id, member_id, id) = ($1, $2, $3) RETURNING true`, actor.TenantID, memberID, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ResolveMemberAccessToken enforces membership suspension. Global account suspension revokes human
// tokens through the database trigger, while pausing an agent keeps its separate credentials.
func (s *Store) ResolveMemberAccessToken(ctx context.Context, raw string) (Principal, error) {
	if !validOpaqueCredential(raw, MemberAccessTokenPrefix) {
		return Principal{}, invalidMemberAccessToken()
	}
	digest := sha256.Sum256([]byte(raw))
	var principal Principal
	// last_used_at is advisory, so it is written at most once a minute per token.
	err := s.db.QueryRowContext(ctx, `WITH token AS (
		SELECT t.id, t.tenant_id, t.member_id, t.last_used_at FROM member_access_tokens t
		JOIN tenant_members m ON (m.tenant_id, m.id) = (t.tenant_id, t.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE t.digest = $1 AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at > clock_timestamp())
		AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active')
	), used AS (
		UPDATE member_access_tokens t SET last_used_at = clock_timestamp() FROM token
		WHERE t.id = token.id AND (token.last_used_at IS NULL OR token.last_used_at < clock_timestamp() - interval '1 minute')
	)
	SELECT tenant_id, member_id FROM token`, digest[:]).Scan(&principal.TenantID, &principal.MemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, invalidMemberAccessToken()
	}
	return principal, err
}
