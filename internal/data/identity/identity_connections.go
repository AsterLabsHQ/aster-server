package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	maxIdentityConnections = 10
	maxTenantDomains       = 20
	defaultSessionHours    = 168
	domainLookupTimeout    = 5 * time.Second
)

func identityConnectionNotFound() error {
	return errs.Concealed("identity_connection_not_found", "登录服务不存在")
}

func staleIdentityConnection() error {
	return conflict("stale_identity_connection", "登录服务配置已更新，请刷新后重试")
}

func connectionSecretScope(tenantID, connectionID string) string {
	return "identity_connections\x00" + tenantID + "\x00" + connectionID + "\x00secret"
}

// writeSignInSettings runs a change of the sign-in settings by an owner who
// signed in recently. Whoever controls sign-in can become any member.
func (s *Service) writeSignInSettings(ctx context.Context, actor authz.Subject, sessionToken string, change func(*sql.Tx) error) error {
	if actor.Kind() != authz.Member {
		return tenantOwnerRequired()
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return err
		}
		if err := requireTenantOwner(ctx, tx, actor); err != nil {
			return err
		}
		if err := RequireRecentMemberSession(ctx, tx, actor.TenantID(), actor.MemberID(), sessionToken); err != nil {
			return err
		}
		return change(tx)
	})
}

func readSignInSettings[T any](ctx context.Context, s *Service, actor authz.Subject, read func(*sql.Tx) (T, error)) (T, error) {
	var result T
	if actor.Kind() != authz.Member {
		return result, tenantOwnerRequired()
	}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantOwner(ctx, tx, actor); err != nil {
			return err
		}
		var err error
		result, err = read(tx)
		return err
	})
	return result, err
}

func appendIdentityAudit(ctx context.Context, tx *sql.Tx, tenantID, memberID, requestID, action string, connectionID *uuid.UUID, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO identity_audit_events (tenant_id,actor_member_id,request_id,action,connection_id,details)
		VALUES ($1,NULLIF($2,''),$3,$4,$5,$6)`, tenantID, memberID, requestID, action, connectionID, encoded)
	return err
}

const identityConnectionSQL = `SELECT id::text,name,issuer,client_id,secret_sealed IS NOT NULL,status,
	tested_revision IS NOT DISTINCT FROM revision,revision,created_at,updated_at,
	COALESCE((SELECT CASE WHEN event.action='connection_failed' THEN event.details->>'reason' END FROM identity_audit_events event
		WHERE event.connection_id=identity_connections.id AND event.action IN ('connection_failed','connection_tested')
		ORDER BY event.id DESC LIMIT 1),'')
	FROM identity_connections WHERE tenant_id=$1`

func scanIdentityConnection(row platformdb.RowScanner) (identitybiz.IdentityConnection, error) {
	var item identitybiz.IdentityConnection
	err := row.Scan(&item.ID, &item.Name, &item.Issuer, &item.ClientID, &item.HasSecret, &item.Status,
		&item.Tested, &item.Revision, &item.CreatedAt, &item.UpdatedAt, &item.LastFailure)
	if errors.Is(err, sql.ErrNoRows) {
		err = identityConnectionNotFound()
	}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	return item, err
}

func loadIdentityConnection(ctx context.Context, tx *sql.Tx, tenantID, id string) (identitybiz.IdentityConnection, error) {
	connectionID, err := uuid.Parse(id)
	if err != nil {
		return identitybiz.IdentityConnection{}, identityConnectionNotFound()
	}
	return scanIdentityConnection(tx.QueryRowContext(ctx, identityConnectionSQL+` AND id=$2`, tenantID, connectionID))
}

func (s *Service) IdentityConnections(ctx context.Context, actor authz.Subject) ([]identitybiz.IdentityConnection, error) {
	return readSignInSettings(ctx, s, actor, func(tx *sql.Tx) ([]identitybiz.IdentityConnection, error) {
		rows, err := tx.QueryContext(ctx, identityConnectionSQL+` ORDER BY created_at,id`, actor.TenantID())
		if err != nil {
			return nil, err
		}
		return platformdb.ScanRows(rows, scanIdentityConnection)
	})
}

func (s *Service) IdentityConnection(ctx context.Context, actor authz.Subject, id string) (identitybiz.IdentityConnection, error) {
	return readSignInSettings(ctx, s, actor, func(tx *sql.Tx) (identitybiz.IdentityConnection, error) {
		return loadIdentityConnection(ctx, tx, actor.TenantID(), id)
	})
}

func normalizeIdentityConnection(input *identitybiz.IdentityConnectionInput) error {
	input.Name, input.Issuer, input.ClientID = strings.TrimSpace(input.Name), strings.TrimSpace(input.Issuer), strings.TrimSpace(input.ClientID)
	if !configText(input.Name, 120) {
		return invalid("invalid_identity_connection", "登录服务名称须为 1 至 120 字")
	}
	issuer, err := url.Parse(input.Issuer)
	if err != nil || len(input.Issuer) > 512 || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil ||
		issuer.RawQuery != "" || issuer.ForceQuery || issuer.Fragment != "" || issuer.Opaque != "" {
		return invalid("invalid_identity_connection", "签发者须为不带参数的 https 地址")
	}
	if !configText(input.ClientID, 255) || len(input.ClientID) > 255 {
		return invalid("invalid_identity_connection", "客户端标识须为 1 至 255 个字符")
	}
	if input.ClientSecret != nil && (*input.ClientSecret == "" || len(*input.ClientSecret) > 4096) {
		return invalid("invalid_identity_connection", "客户端密钥须为 1 至 4096 字节")
	}
	return nil
}

func (s *Service) CreateIdentityConnection(ctx context.Context, actor authz.Subject, requestID, sessionToken string, input identitybiz.IdentityConnectionInput) (identitybiz.IdentityConnection, error) {
	if s.secrets == nil {
		return identitybiz.IdentityConnection{}, identityKeyRequired()
	}
	if err := normalizeIdentityConnection(&input); err != nil {
		return identitybiz.IdentityConnection{}, err
	}
	id, err := platformid.NewUUIDv7()
	if err != nil {
		return identitybiz.IdentityConnection{}, err
	}
	var sealed []byte
	if input.ClientSecret != nil {
		if sealed, err = s.secrets.seal(connectionSecretScope(actor.TenantID(), id.String()), *input.ClientSecret); err != nil {
			return identitybiz.IdentityConnection{}, err
		}
	}
	var result identitybiz.IdentityConnection
	err = s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM identity_connections WHERE tenant_id=$1`, actor.TenantID()).Scan(&count); err != nil {
			return err
		}
		if count >= maxIdentityConnections {
			return conflict("identity_connection_limit", "一个组织最多配置 10 个登录服务")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO identity_connections (tenant_id,id,name,issuer,client_id,secret_sealed)
			VALUES ($1,$2,$3,$4,$5,$6)`, actor.TenantID(), id, input.Name, input.Issuer, input.ClientID, sealed); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "connection_created", &id,
			map[string]any{"name": input.Name, "issuer": input.Issuer, "clientId": input.ClientID}); err != nil {
			return err
		}
		result, err = loadIdentityConnection(ctx, tx, actor.TenantID(), id.String())
		return err
	})
	return result, err
}

func (s *Service) UpdateIdentityConnection(ctx context.Context, actor authz.Subject, requestID, sessionToken, id string, input identitybiz.IdentityConnectionInput) (identitybiz.IdentityConnection, error) {
	if s.secrets == nil {
		return identitybiz.IdentityConnection{}, identityKeyRequired()
	}
	if err := normalizeIdentityConnection(&input); err != nil {
		return identitybiz.IdentityConnection{}, err
	}
	var result identitybiz.IdentityConnection
	err := s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		before, err := loadIdentityConnection(ctx, tx, actor.TenantID(), id)
		if err != nil {
			return err
		}
		if before.Revision != input.ExpectedRevision {
			return staleIdentityConnection()
		}
		moved := before.Issuer != input.Issuer || before.ClientID != input.ClientID
		// Another application can give the same person another subject.
		if moved && before.Status != "draft" {
			return conflict("identity_connection_in_use", "启用过的登录服务不能更改签发者和客户端标识，请新建一个")
		}
		connectionID := uuid.MustParse(before.ID)
		var sealed []byte
		if input.ClientSecret != nil {
			if sealed, err = s.secrets.seal(connectionSecretScope(actor.TenantID(), before.ID), *input.ClientSecret); err != nil {
				return err
			}
		}
		// A new name does not need a new test.
		if _, err := tx.ExecContext(ctx, `UPDATE identity_connections SET name=$3,issuer=$4,client_id=$5,
			secret_sealed=COALESCE($6,secret_sealed),revision=revision+1,updated_at=statement_timestamp(),
			tested_revision=CASE WHEN $7 THEN NULL WHEN tested_revision=revision THEN revision+1 END
			WHERE (tenant_id,id)=($1,$2)`, actor.TenantID(), connectionID, input.Name, input.Issuer, input.ClientID, sealed,
			moved || sealed != nil); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "connection_updated", &connectionID,
			map[string]any{"name": input.Name, "issuer": input.Issuer, "clientId": input.ClientID, "secretChanged": sealed != nil}); err != nil {
			return err
		}
		result, err = loadIdentityConnection(ctx, tx, actor.TenantID(), before.ID)
		return err
	})
	return result, err
}

func (s *Service) SetIdentityConnectionActive(ctx context.Context, actor authz.Subject, requestID, sessionToken, id string, active bool) (identitybiz.IdentityConnection, error) {
	var result identitybiz.IdentityConnection
	err := s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		before, err := loadIdentityConnection(ctx, tx, actor.TenantID(), id)
		if err != nil {
			return err
		}
		result = before
		if (before.Status == "active") == active || !active && before.Status == "draft" {
			return nil
		}
		connectionID := uuid.MustParse(before.ID)
		status, action := "active", "connection_activated"
		if active && !before.Tested {
			return conflict("identity_connection_not_tested", "请先用当前配置测试登录")
		}
		if !active {
			status, action = "disabled", "connection_disabled"
			if err := requireOtherSignInMethod(ctx, tx, actor.TenantID(), connectionID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at=GREATEST(clock_timestamp(),created_at)
				WHERE tenant_id=$1 AND connection_id=$2 AND revoked_at IS NULL`, actor.TenantID(), connectionID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE identity_connections SET status=$3,updated_at=statement_timestamp()
			WHERE (tenant_id,id)=($1,$2)`, actor.TenantID(), connectionID, status); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, action, &connectionID, nil); err != nil {
			return err
		}
		result, err = loadIdentityConnection(ctx, tx, actor.TenantID(), before.ID)
		return err
	})
	return result, err
}

// requireOtherSignInMethod keeps one way in for members and preserves a ready
// connection when enforced SSO is active.
func requireOtherSignInMethod(ctx context.Context, tx *sql.Tx, tenantID string, without uuid.UUID) error {
	if without != uuid.Nil {
		var ssoReq, anotherReady bool
		err := tx.QueryRowContext(ctx, `SELECT
			COALESCE((SELECT sso_required FROM tenant_sign_in_policies WHERE tenant_id=$1),false),
			EXISTS (SELECT 1 FROM identity_connections WHERE tenant_id=$1 AND id<>$2 AND status='active' AND tested_revision IS NOT DISTINCT FROM revision)`,
			tenantID, without).Scan(&ssoReq, &anotherReady)
		if err != nil {
			return err
		}
		if ssoReq && !anotherReady {
			return conflict("sso_connection_required", "强制单点登录至少需要保留一个已启用且通过测试的登录服务")
		}
	}
	var another bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT password_enabled FROM tenant_sign_in_policies WHERE tenant_id=$1),true)
		OR EXISTS (SELECT 1 FROM identity_connections WHERE tenant_id=$1 AND id<>$2 AND status='active')`, tenantID, without).Scan(&another)
	if err == nil && !another {
		return conflict("sign_in_method_required", "请先启用密码登录或另一个登录服务")
	}
	return err
}

func (s *Service) DeleteIdentityConnection(ctx context.Context, actor authz.Subject, requestID, sessionToken, id string) error {
	return s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		before, err := loadIdentityConnection(ctx, tx, actor.TenantID(), id)
		if err != nil {
			return err
		}
		connectionID := uuid.MustParse(before.ID)
		var linked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM external_identities WHERE tenant_id=$1 AND connection_id=$2)`,
			actor.TenantID(), connectionID).Scan(&linked); err != nil {
			return err
		}
		if before.Status == "active" || linked {
			return conflict("identity_connection_in_use", "登录服务已启用或已有成员关联，只能停用")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM identity_connections WHERE (tenant_id,id)=($1,$2)`, actor.TenantID(), connectionID); err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "connection_deleted", &connectionID,
			map[string]any{"name": before.Name})
	})
}

func loadSignInPolicy(ctx context.Context, tx *sql.Tx, tenantID string) (identitybiz.SignInPolicy, error) {
	policy := identitybiz.SignInPolicy{
		PasswordEnabled:    true,
		JoinMode:           identitybiz.JoinInviteOnly,
		SessionHours:       defaultSessionHours,
		EmergencyMemberIDs: []string{},
	}
	var tokenMaxDays sql.NullInt32
	err := tx.QueryRowContext(ctx, `SELECT password_enabled,join_mode,session_hours,sso_required,token_max_days,revision
		FROM tenant_sign_in_policies WHERE tenant_id=$1`, tenantID).
		Scan(&policy.PasswordEnabled, &policy.JoinMode, &policy.SessionHours, &policy.SSORequired, &tokenMaxDays, &policy.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err != nil {
		return identitybiz.SignInPolicy{}, err
	}
	if tokenMaxDays.Valid {
		days := int(tokenMaxDays.Int32)
		policy.TokenMaxDays = &days
	}
	rows, err := tx.QueryContext(ctx, `SELECT member_id FROM tenant_emergency_accounts
		WHERE tenant_id=$1 ORDER BY member_id COLLATE "C"`, tenantID)
	if err != nil {
		return identitybiz.SignInPolicy{}, err
	}
	ids, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return identitybiz.SignInPolicy{}, err
	}
	policy.EmergencyMemberIDs = sliceOrEmpty(ids)
	return policy, nil
}

func (s *Service) SignInPolicy(ctx context.Context, actor authz.Subject) (identitybiz.SignInPolicy, error) {
	return readSignInSettings(ctx, s, actor, func(tx *sql.Tx) (identitybiz.SignInPolicy, error) {
		return loadSignInPolicy(ctx, tx, actor.TenantID())
	})
}

func normalizeEmergencyMemberIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(raw))
	ids := make([]string, 0, len(raw))
	for _, id := range raw {
		if id == "" || strings.TrimSpace(id) != id {
			return nil, invalid("invalid_emergency_owner", "应急所有者须为已启用且设置密码并验证邮箱的个人账号组织所有者")
		}
		if _, dup := seen[id]; dup {
			return nil, invalid("invalid_emergency_owner", "应急所有者列表不能包含重复成员")
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func requireValidEmergencyOwnersTx(ctx context.Context, tx *sql.Tx, tenantID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_members m
		JOIN tenant_admins a ON (a.tenant_id,a.member_id)=(m.tenant_id,m.id)
		JOIN users u ON u.id=m.user_id
		JOIN account_passwords p ON p.user_id=u.id
		WHERE m.tenant_id=$1 AND m.id=ANY($2::text[])
			AND a.role='owner'
			AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL
			AND u.status='active' AND u.managed_by_tenant_id IS NULL
			AND p.password_hash IS NOT NULL
			AND EXISTS (
				SELECT 1 FROM account_contacts c
				WHERE c.user_id=u.id AND c.kind='email' AND c.verified_at IS NOT NULL
			)`, tenantID, memberIDs).Scan(&count); err != nil {
		return err
	}
	if count != len(memberIDs) {
		return invalid("invalid_emergency_owner", "应急所有者须为已启用且设置密码并验证邮箱的个人账号组织所有者")
	}
	return nil
}

// removeEmergencyOwnerTx drops a demoted or deactivated owner from the
// emergency list and refuses to leave enforced SSO without an emergency owner.
func removeEmergencyOwnerTx(ctx context.Context, tx *sql.Tx, tenantID, memberID string) error {
	var ssoReq, listed, another bool
	err := tx.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT sso_required FROM tenant_sign_in_policies WHERE tenant_id=$1),false),
		EXISTS (SELECT 1 FROM tenant_emergency_accounts WHERE (tenant_id,member_id)=($1,$2)),
		EXISTS (
			SELECT 1 FROM tenant_emergency_accounts e
			JOIN tenant_admins a ON (a.tenant_id,a.member_id)=(e.tenant_id,e.member_id)
			JOIN tenant_members m ON (m.tenant_id,m.id)=(e.tenant_id,e.member_id)
			JOIN users u ON u.id=m.user_id
			WHERE e.tenant_id=$1 AND e.member_id<>$2 AND a.role='owner'
				AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'
		)`, tenantID, memberID).Scan(&ssoReq, &listed, &another)
	if err != nil {
		return err
	}
	if !listed {
		return nil
	}
	if ssoReq && !another {
		return conflict("emergency_owner_required", "强制单点登录至少需要保留一位应急所有者")
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM tenant_emergency_accounts WHERE (tenant_id,member_id)=($1,$2)`, tenantID, memberID)
	return err
}

func isEmergencyOwnerTx(ctx context.Context, tx *sql.Tx, tenantID, memberID string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_emergency_accounts e
		JOIN tenant_admins a ON (a.tenant_id,a.member_id)=(e.tenant_id,e.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(e.tenant_id,e.member_id)
		JOIN users u ON u.id=m.user_id
		WHERE (e.tenant_id,e.member_id)=($1,$2)
			AND a.role='owner'
			AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL
			AND u.status='active' AND u.managed_by_tenant_id IS NULL
	)`, tenantID, memberID).Scan(&ok)
	return ok, err
}

func (s *Service) UpdateSignInPolicy(ctx context.Context, actor authz.Subject, requestID, sessionToken string, input identitybiz.SignInPolicyInput) (identitybiz.SignInPolicy, error) {
	if input.JoinMode != identitybiz.JoinInviteOnly && input.JoinMode != identitybiz.JoinSSO || input.SessionHours < 1 || input.SessionHours > 720 {
		return identitybiz.SignInPolicy{}, invalid("invalid_sign_in_policy", "加入方式须为 invite_only 或 sso，会话时长须为 1 至 720 小时")
	}
	if input.TokenMaxDays != nil && (*input.TokenMaxDays < 1 || *input.TokenMaxDays > 365) {
		return identitybiz.SignInPolicy{}, invalid("invalid_sign_in_policy", "访问令牌最长有效期须为 1 至 365 天")
	}
	emergencyIDs, err := normalizeEmergencyMemberIDs(input.EmergencyMemberIDs)
	if err != nil {
		return identitybiz.SignInPolicy{}, err
	}
	// Emergency sign-in depends on verification codes and outbound alert mails.
	if input.SSORequired && s.secrets == nil {
		return identitybiz.SignInPolicy{}, identityKeyRequired()
	}
	var result identitybiz.SignInPolicy
	err = s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		before, err := loadSignInPolicy(ctx, tx, actor.TenantID())
		if err != nil {
			return err
		}
		if before.Revision != input.ExpectedRevision {
			return conflict("stale_sign_in_policy", "登录策略已更新，请刷新后重试")
		}
		if err := requireValidEmergencyOwnersTx(ctx, tx, actor.TenantID(), emergencyIDs); err != nil {
			return err
		}
		if input.SSORequired {
			if !before.SSORequired {
				// Nobody could enter while the platform refuses this method.
				if err := requirePlatformMethodAllowedTx(ctx, tx, identitybiz.SignInMethodSSO); err != nil {
					return err
				}
			}
			var readyConnection, ownerSignedIn bool
			if err := tx.QueryRowContext(ctx, `SELECT
				EXISTS (SELECT 1 FROM identity_connections WHERE tenant_id=$1 AND status='active' AND tested_revision IS NOT DISTINCT FROM revision),
				EXISTS (
					SELECT 1 FROM external_identities e
					JOIN identity_connections c ON (c.tenant_id,c.id)=(e.tenant_id,e.connection_id)
					WHERE (e.tenant_id,e.member_id)=($1,$2) AND c.status='active' AND e.last_login_at IS NOT NULL
				)`, actor.TenantID(), actor.MemberID()).Scan(&readyConnection, &ownerSignedIn); err != nil {
				return err
			}
			if !readyConnection {
				return conflict("sso_connection_not_ready", "请先启用至少一个已通过当前配置测试的登录服务")
			}
			if !ownerSignedIn {
				return conflict("sso_owner_not_linked", "请先使用本组织已启用的登录服务完成一次登录")
			}
			if len(emergencyIDs) == 0 {
				return conflict("emergency_owner_required", "强制单点登录至少需要指定一位应急所有者")
			}
		}
		var tokenMaxDays *int
		if input.TokenMaxDays != nil {
			days := *input.TokenMaxDays
			tokenMaxDays = &days
		}
		result = identitybiz.SignInPolicy{
			PasswordEnabled:    input.PasswordEnabled,
			JoinMode:           input.JoinMode,
			SessionHours:       input.SessionHours,
			SSORequired:        input.SSORequired,
			EmergencyMemberIDs: emergencyIDs,
			TokenMaxDays:       tokenMaxDays,
			Revision:           before.Revision + 1,
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_sign_in_policies
			(tenant_id,password_enabled,join_mode,session_hours,sso_required,token_max_days,revision)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (tenant_id) DO UPDATE SET password_enabled=excluded.password_enabled,
				join_mode=excluded.join_mode,session_hours=excluded.session_hours,
				sso_required=excluded.sso_required,token_max_days=excluded.token_max_days,
				revision=excluded.revision,updated_at=statement_timestamp()`,
			actor.TenantID(), result.PasswordEnabled, result.JoinMode, result.SessionHours,
			result.SSORequired, result.TokenMaxDays, result.Revision); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_emergency_accounts WHERE tenant_id=$1`, actor.TenantID()); err != nil {
			return err
		}
		if len(emergencyIDs) > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_emergency_accounts (tenant_id,member_id)
				SELECT $1, id FROM unnest($2::text[]) AS id`, actor.TenantID(), emergencyIDs); err != nil {
				return err
			}
		}
		if err := requireOtherSignInMethod(ctx, tx, actor.TenantID(), uuid.Nil); err != nil {
			return err
		}
		if !before.SSORequired && result.SSORequired {
			// End all sessions that did not come from an active OIDC connection.
			if _, err := tx.ExecContext(ctx, `UPDATE member_sessions SET revoked_at=GREATEST(clock_timestamp(),created_at)
				WHERE tenant_id=$1 AND revoked_at IS NULL
					AND (method<>'oidc' OR NOT EXISTS (
						SELECT 1 FROM identity_connections c
						WHERE (c.tenant_id,c.id)=(member_sessions.tenant_id,member_sessions.connection_id)
							AND c.status='active'
					))`, actor.TenantID()); err != nil {
				return err
			}
		}
		return appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "sign_in_policy_updated", nil,
			map[string]any{
				"passwordEnabled":    result.PasswordEnabled,
				"joinMode":           result.JoinMode,
				"sessionHours":       result.SessionHours,
				"ssoRequired":        result.SSORequired,
				"emergencyMemberIds": result.EmergencyMemberIDs,
				"tokenMaxDays":       result.TokenMaxDays,
			})
	})
	return result, err
}

// OperatorDisableSSORequired switches enforced SSO off for an organization when
// its external sign-in service is unavailable and records an audit event.
func (s *Service) OperatorDisableSSORequired(ctx context.Context, tenant string) error {
	tenant = strings.TrimSpace(tenant)
	if tenant == "" {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var tenantID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM tenants
			WHERE id=$1 OR slug=$1 ORDER BY id=$1 DESC LIMIT 1 FOR NO KEY UPDATE`, tenant).Scan(&tenantID)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("tenant_not_found", "组织不存在或无法访问")
		}
		if err != nil {
			return err
		}
		before, err := loadSignInPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if !before.SSORequired {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_sign_in_policies
			SET sso_required=false,revision=revision+1,updated_at=statement_timestamp()
			WHERE tenant_id=$1`, tenantID); err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, tenantID, "", "operator", "sso_required_disabled", nil,
			map[string]any{"source": "operator", "previousRevision": before.Revision, "revision": before.Revision + 1})
	})
}

func domainRecordName(domain string) string {
	return "_aster-challenge." + domain
}

func domainRecordValue(challenge string) string {
	return "aster-verify=" + challenge
}

func buildTenantDomain(domain, challenge string, verifiedAt, lastCheckedAt *time.Time) identitybiz.TenantDomain {
	item := identitybiz.TenantDomain{
		Domain:      domain,
		RecordName:  domainRecordName(domain),
		RecordValue: domainRecordValue(challenge),
	}
	if verifiedAt != nil {
		utc := verifiedAt.UTC()
		item.VerifiedAt = &utc
	}
	if lastCheckedAt != nil {
		utc := lastCheckedAt.UTC()
		item.LastCheckedAt = &utc
	}
	return item
}

func scanTenantDomain(row platformdb.RowScanner) (identitybiz.TenantDomain, error) {
	var domain, challenge string
	var verifiedAt, lastCheckedAt *time.Time
	if err := row.Scan(&domain, &challenge, &verifiedAt, &lastCheckedAt); err != nil {
		return identitybiz.TenantDomain{}, err
	}
	return buildTenantDomain(domain, challenge, verifiedAt, lastCheckedAt), nil
}

func domainNotFound() error {
	return missing("domain_not_found", "域名不存在")
}

func domainNotVerified() error {
	return conflict("domain_not_verified", "未检测到匹配的域名验证 TXT 记录")
}

func domainTaken() error {
	return conflict("domain_taken", "该域名已被其他组织验证")
}

func (s *Service) TenantDomains(ctx context.Context, actor authz.Subject) ([]identitybiz.TenantDomain, error) {
	return readSignInSettings(ctx, s, actor, func(tx *sql.Tx) ([]identitybiz.TenantDomain, error) {
		rows, err := tx.QueryContext(ctx, `SELECT domain,challenge,verified_at,last_checked_at
			FROM tenant_domains WHERE tenant_id=$1 ORDER BY created_at,domain COLLATE "C"`, actor.TenantID())
		if err != nil {
			return nil, err
		}
		items, err := platformdb.ScanRows(rows, scanTenantDomain)
		return sliceOrEmpty(items), err
	})
}

func (s *Service) CreateTenantDomain(ctx context.Context, actor authz.Subject, requestID, sessionToken, rawDomain string) (identitybiz.TenantDomain, error) {
	domain, ok := identitybiz.NormalizeDomain(rawDomain)
	if !ok {
		return identitybiz.TenantDomain{}, invalid("invalid_domain", "请输入有效的域名")
	}
	challenge := newOpaqueCredential("")
	var result identitybiz.TenantDomain
	err := s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		var exists, taken bool
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM tenant_domains WHERE (tenant_id,domain)=($1,$2)),
			EXISTS (SELECT 1 FROM tenant_domains WHERE domain=$2 AND verified_at IS NOT NULL),
			(SELECT count(*) FROM tenant_domains WHERE tenant_id=$1)`,
			actor.TenantID(), domain).Scan(&exists, &taken, &count); err != nil {
			return err
		}
		if exists {
			return conflict("domain_exists", "该域名已添加到当前组织")
		}
		if taken {
			return domainTaken()
		}
		if count >= maxTenantDomains {
			return conflict("domain_limit_reached", "一个组织最多配置 20 个域名")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_domains (tenant_id,domain,challenge)
			VALUES ($1,$2,$3)`, actor.TenantID(), domain, challenge); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "domain_created", nil,
			map[string]any{"domain": domain}); err != nil {
			return err
		}
		result = buildTenantDomain(domain, challenge, nil, nil)
		return nil
	})
	return result, err
}

// VerifyTenantDomain performs the DNS TXT lookup outside any database
// transaction so slow resolvers never hold locks or connections.
func (s *Service) VerifyTenantDomain(ctx context.Context, actor authz.Subject, requestID, sessionToken, rawDomain string) (identitybiz.TenantDomain, error) {
	domain, ok := identitybiz.NormalizeDomain(rawDomain)
	if !ok {
		return identitybiz.TenantDomain{}, domainNotFound()
	}
	var challenge string
	var result identitybiz.TenantDomain
	var alreadyVerified bool
	err := s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		var verifiedAt, lastCheckedAt *time.Time
		var tooSoon bool
		err := tx.QueryRowContext(ctx, `SELECT challenge,verified_at,last_checked_at,
			last_checked_at IS NOT NULL AND last_checked_at>statement_timestamp()-interval '10 seconds'
			FROM tenant_domains WHERE (tenant_id,domain)=($1,$2) FOR UPDATE`,
			actor.TenantID(), domain).Scan(&challenge, &verifiedAt, &lastCheckedAt, &tooSoon)
		if errors.Is(err, sql.ErrNoRows) {
			return domainNotFound()
		}
		if err != nil {
			return err
		}
		if verifiedAt != nil {
			alreadyVerified = true
			result = buildTenantDomain(domain, challenge, verifiedAt, lastCheckedAt)
			return nil
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM tenant_domains WHERE domain=$1 AND verified_at IS NOT NULL AND tenant_id<>$2
		)`, domain, actor.TenantID()).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return domainTaken()
		}
		if tooSoon {
			return errs.TooManyRequests("domain_check_too_soon", "域名验证过于频繁，请 10 秒后再试")
		}
		_, err = tx.ExecContext(ctx, `UPDATE tenant_domains SET last_checked_at=statement_timestamp()
			WHERE (tenant_id,domain)=($1,$2)`, actor.TenantID(), domain)
		return err
	})
	if err != nil || alreadyVerified {
		return result, err
	}

	resolver := s.dns
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	lookupCtx, cancel := context.WithTimeout(ctx, domainLookupTimeout)
	defer cancel()
	records, err := resolver.LookupTXT(lookupCtx, domainRecordName(domain))
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return identitybiz.TenantDomain{}, domainNotVerified()
		}
		return identitybiz.TenantDomain{}, errs.New(errs.StatusServiceUnavailable, errs.CodeDomainLookupFailed, "无法查询域名 TXT 记录，请稍后重试").WithCause(err)
	}
	expected := domainRecordValue(challenge)
	matched := false
	for _, record := range records {
		if strings.TrimSpace(record) == expected {
			matched = true
			break
		}
	}
	if !matched {
		return identitybiz.TenantDomain{}, domainNotVerified()
	}

	err = s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		var currentChallenge string
		var verifiedAt, lastCheckedAt *time.Time
		err := tx.QueryRowContext(ctx, `SELECT challenge,verified_at,last_checked_at
			FROM tenant_domains WHERE (tenant_id,domain)=($1,$2) FOR UPDATE`,
			actor.TenantID(), domain).Scan(&currentChallenge, &verifiedAt, &lastCheckedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return domainNotFound()
		}
		if err != nil {
			return err
		}
		if currentChallenge != challenge {
			return domainNotVerified()
		}
		if verifiedAt != nil {
			result = buildTenantDomain(domain, currentChallenge, verifiedAt, lastCheckedAt)
			return nil
		}
		err = tx.QueryRowContext(ctx, `UPDATE tenant_domains SET verified_at=statement_timestamp()
			WHERE (tenant_id,domain)=($1,$2) RETURNING verified_at,last_checked_at`,
			actor.TenantID(), domain).Scan(&verifiedAt, &lastCheckedAt)
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "tenant_domains_verified_unique" {
			return domainTaken()
		}
		if err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "domain_verified", nil,
			map[string]any{"domain": domain}); err != nil {
			return err
		}
		result = buildTenantDomain(domain, currentChallenge, verifiedAt, lastCheckedAt)
		return nil
	})
	return result, err
}

func (s *Service) DeleteTenantDomain(ctx context.Context, actor authz.Subject, requestID, sessionToken, rawDomain string) error {
	domain, ok := identitybiz.NormalizeDomain(rawDomain)
	if !ok {
		return domainNotFound()
	}
	return s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		var deleted string
		err := tx.QueryRowContext(ctx, `DELETE FROM tenant_domains WHERE (tenant_id,domain)=($1,$2) RETURNING domain`,
			actor.TenantID(), domain).Scan(&deleted)
		if errors.Is(err, sql.ErrNoRows) {
			return domainNotFound()
		}
		if err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "domain_deleted", nil,
			map[string]any{"domain": deleted})
	})
}

// SignInMethods is public: it names the organization at an address and the
// ways to enter it.
func (s *Service) SignInMethods(ctx context.Context, tenantID string) (identitybiz.SignInMethods, error) {
	result := identitybiz.SignInMethods{Connections: []identitybiz.SignInConnection{}}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT name FROM tenants WHERE id=$1`, tenantID).Scan(&result.TenantName); err != nil {
			return err
		}
		policy, err := loadSignInPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		platform, err := loadPlatformSettingsTx(ctx, tx, false)
		if err != nil {
			return err
		}
		result.Password = !policy.SSORequired && policy.PasswordEnabled && slices.Contains(platform.AllowedMethods, identitybiz.SignInMethodPassword)
		if s.secrets == nil || s.oidc == nil || !slices.Contains(platform.AllowedMethods, identitybiz.SignInMethodSSO) {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT id::text,name FROM identity_connections WHERE tenant_id=$1 AND status='active'
			ORDER BY created_at,id`, tenantID)
		if err != nil {
			return err
		}
		result.Connections, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.SignInConnection, error) {
			var item identitybiz.SignInConnection
			err := row.Scan(&item.ID, &item.Name)
			return item, err
		})
		return err
	})
	return result, err
}
