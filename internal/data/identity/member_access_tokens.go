package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func invalidMemberAccessToken() error {
	return errs.Unauthorized("invalid_member_access_token", "成员访问令牌无效、已撤销或已过期")
}

const memberAccessTokenColumns = `id, member_id, name, issued_by_member_id, created_at, expires_at, last_used_at, revoked_at`

func scanMemberAccessToken(row platformdb.RowScanner) (identitybiz.MemberAccessToken, error) {
	var token identitybiz.MemberAccessToken
	if err := row.Scan(&token.ID, &token.MemberID, &token.Name, &token.IssuedBy, &token.CreatedAt,
		&token.ExpiresAt, &token.LastUsedAt, &token.RevokedAt); err != nil {
		return identitybiz.MemberAccessToken{}, err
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

// Members may list and revoke their own tokens. Administrators can also
// manage another member's tokens. Only the person can issue their own
// token, while only an administrator can issue an agent's token.
func authorizeMemberAccessTokens(ctx context.Context, tx *sql.Tx, subject authz.Subject, memberID string, action memberAccessTokenAction) error {
	if subject.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), memberAccessTokenManagePermission)
	if err != nil {
		return err
	}
	if action != memberAccessTokenList {
		// Serialize writes with tenant member deactivation before locking the linked
		// account or touching a credential row.
		if err := lockTenantDirectory(ctx, tx, scope.TenantID(), false); err != nil {
			return err
		}
		if err := lockMemberAccessTokenActorAccount(ctx, scope); err != nil {
			return err
		}
	}
	self := scope.Subject().MemberID() == memberID
	if self {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
	} else if err := requireTenantAdmin(ctx, tx, subject); err != nil {
		return err
	}
	var kind string
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT kind, disabled_at IS NULL FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
		scope.TenantID(), memberID).Scan(&kind, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return errs.Concealed("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	if err != nil || action != memberAccessTokenIssue {
		return err
	}
	switch {
	case !active:
		return errs.Conflict("tenant_member_inactive", "该成员已停用")
	case kind == MemberKindHuman && !self:
		return errs.Forbidden("member_token_self_service_only", "个人访问令牌只能由成员本人创建")
	case kind == MemberKindAgent && self:
		return errs.Forbidden("agent_token_admin_only", "智能体的访问令牌由租户管理员签发")
	default:
		return nil
	}
}

// Global suspension updates the account before revoking its credentials.
// Lock the caller's account in that order, then verify its live status.
func lockMemberAccessTokenActorAccount(ctx context.Context, scope authz.Context[sql.Tx]) error {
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

func (s *Service) IssueMemberAccessToken(ctx context.Context, subject authz.Subject, memberID string, input identitybiz.IssueMemberAccessTokenInput) (identitybiz.IssuedMemberAccessToken, error) {
	name := strings.TrimSpace(input.Name)
	if !configText(name, 80) {
		return identitybiz.IssuedMemberAccessToken{}, errs.Invalid("invalid_member_access_token_name", "令牌名称须为 1 至 80 字")
	}
	if input.ExpiresInDays != nil && (*input.ExpiresInDays < 1 || *input.ExpiresInDays > 366) {
		return identitybiz.IssuedMemberAccessToken{}, errs.Invalid("invalid_member_access_token_expiry", "有效期须为 1 至 366 天")
	}
	var issued identitybiz.IssuedMemberAccessToken
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := authorizeMemberAccessTokens(ctx, tx, subject, memberID, memberAccessTokenIssue); err != nil {
			return err
		}
		var tokenMaxDays sql.NullInt32
		err := tx.QueryRowContext(ctx, `SELECT token_max_days FROM tenant_sign_in_policies WHERE tenant_id = $1`,
			subject.TenantID()).Scan(&tokenMaxDays)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if tokenMaxDays.Valid {
			if input.ExpiresInDays == nil {
				return errs.Invalid("token_expiry_required", "组织要求为访问令牌设置有效期")
			}
			if *input.ExpiresInDays > int(tokenMaxDays.Int32) {
				return errs.Invalid("token_expiry_too_long", "访问令牌有效期超过组织允许的上限")
			}
		}
		var accountID uuid.NullUUID
		if err := tx.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
			subject.TenantID(), memberID).Scan(&accountID); err != nil {
			return err
		}
		if accountID.Valid {
			if err := requireActiveUserAccount(ctx, tx, accountID.UUID); err != nil {
				return err
			}
		}
		id, err := platformid.NewUUIDv7()
		if err != nil {
			return err
		}
		token := newOpaqueCredential(identitybiz.MemberAccessTokenPrefix)
		digest := sha256.Sum256([]byte(token))
		value, err := scanMemberAccessToken(tx.QueryRowContext(ctx, `INSERT INTO member_access_tokens
			(id, tenant_id, member_id, name, digest, issued_by_member_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp() + make_interval(days => $7::integer))
			RETURNING `+memberAccessTokenColumns, id, subject.TenantID(), memberID, name, digest[:], subject.MemberID(), input.ExpiresInDays))
		if err != nil {
			return err
		}
		issued = identitybiz.IssuedMemberAccessToken{MemberAccessToken: value, Token: token}
		return nil
	})
	return issued, err
}

func (s *Service) MemberAccessTokens(ctx context.Context, subject authz.Subject, memberID string) ([]identitybiz.MemberAccessToken, error) {
	var tokens []identitybiz.MemberAccessToken
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := authorizeMemberAccessTokens(ctx, tx, subject, memberID, memberAccessTokenList); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+memberAccessTokenColumns+` FROM member_access_tokens
			WHERE (tenant_id, member_id) = ($1, $2) ORDER BY created_at DESC, id DESC`, subject.TenantID(), memberID)
		if err != nil {
			return err
		}
		tokens, err = platformdb.ScanRows(rows, scanMemberAccessToken)
		return err
	})
	return tokens, err
}

func (s *Service) RevokeMemberAccessToken(ctx context.Context, subject authz.Subject, memberID, tokenID string) error {
	notFound := errs.Concealed("member_access_token_not_found", "成员访问令牌不存在或无法访问")
	id, err := uuid.Parse(tokenID)
	if err != nil {
		return notFound
	}
	return s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := authorizeMemberAccessTokens(ctx, tx, subject, memberID, memberAccessTokenRevoke); err != nil {
			return err
		}
		var found bool
		err := tx.QueryRowContext(ctx, `UPDATE member_access_tokens SET revoked_at = COALESCE(revoked_at, clock_timestamp())
			WHERE (tenant_id, member_id, id) = ($1, $2, $3) RETURNING true`, subject.TenantID(), memberID, id).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound
		}
		return err
	})
}

// ResolveMemberAccessToken enforces membership suspension. Global account
// suspension revokes human tokens through the database trigger, while pausing
// an agent keeps its separate credentials.
func (s *Service) ResolveMemberAccessToken(ctx context.Context, tenantID, raw string) (authz.Subject, error) {
	if tenantID == "" || !validOpaqueCredential(raw, identitybiz.MemberAccessTokenPrefix) {
		return authz.Subject{}, invalidMemberAccessToken()
	}
	digest := sha256.Sum256([]byte(raw))
	var memberID string
	// last_used_at is advisory, so it is written at most once a minute per token.
	err := s.tx.DB().QueryRowContext(ctx, `WITH token AS (
		SELECT t.id, t.tenant_id, t.member_id, t.last_used_at FROM member_access_tokens t
		JOIN tenant_members m ON (m.tenant_id, m.id) = (t.tenant_id, t.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		LEFT JOIN tenant_sign_in_policies p ON p.tenant_id = t.tenant_id
		WHERE t.digest = $1 AND t.tenant_id = $2 AND t.revoked_at IS NULL
		AND (t.expires_at IS NULL OR t.expires_at > clock_timestamp())
		AND (p.token_max_days IS NULL OR t.created_at + make_interval(days => p.token_max_days) > clock_timestamp())
		AND m.disabled_at IS NULL AND m.left_at IS NULL AND (m.user_id IS NULL OR u.status = 'active')
		AND (
			NOT COALESCE(p.sso_required, false)
			OR m.kind = 'agent'
			OR EXISTS (
				SELECT 1 FROM tenant_emergency_accounts e
				JOIN tenant_admins a ON (a.tenant_id, a.member_id) = (e.tenant_id, e.member_id)
				WHERE (e.tenant_id, e.member_id) = (m.tenant_id, m.id) AND a.role = 'owner'
			)
			OR EXISTS (
				SELECT 1 FROM external_identities ei
				JOIN identity_connections ic ON (ic.tenant_id, ic.id) = (ei.tenant_id, ei.connection_id)
				WHERE (ei.tenant_id, ei.member_id) = (m.tenant_id, m.id)
					AND ic.status = 'active'
					AND ei.last_login_at > clock_timestamp() - interval '30 days'
			)
		)
	), used AS (
		UPDATE member_access_tokens t SET last_used_at = clock_timestamp() FROM token
		WHERE (t.tenant_id,t.id) = (token.tenant_id,token.id) AND (token.last_used_at IS NULL OR token.last_used_at < clock_timestamp() - interval '1 minute')
	)
	SELECT member_id FROM token`, digest[:], tenantID).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.Subject{}, invalidMemberAccessToken()
	}
	if err != nil {
		return authz.Subject{}, err
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		return authz.Subject{}, invalidMemberAccessToken()
	}
	return subject, nil
}
