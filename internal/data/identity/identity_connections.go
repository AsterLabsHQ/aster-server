package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	maxIdentityConnections = 10
	defaultSessionHours    = 168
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

// requireOtherSignInMethod keeps one way in for members who are not owners.
func requireOtherSignInMethod(ctx context.Context, tx *sql.Tx, tenantID string, without uuid.UUID) error {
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
	policy := identitybiz.SignInPolicy{PasswordEnabled: true, JoinMode: identitybiz.JoinInviteOnly, SessionHours: defaultSessionHours}
	err := tx.QueryRowContext(ctx, `SELECT password_enabled,join_mode,session_hours,revision FROM tenant_sign_in_policies WHERE tenant_id=$1`,
		tenantID).Scan(&policy.PasswordEnabled, &policy.JoinMode, &policy.SessionHours, &policy.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return policy, err
}

func (s *Service) SignInPolicy(ctx context.Context, actor authz.Subject) (identitybiz.SignInPolicy, error) {
	return readSignInSettings(ctx, s, actor, func(tx *sql.Tx) (identitybiz.SignInPolicy, error) {
		return loadSignInPolicy(ctx, tx, actor.TenantID())
	})
}

func (s *Service) UpdateSignInPolicy(ctx context.Context, actor authz.Subject, requestID, sessionToken string, input identitybiz.SignInPolicyInput) (identitybiz.SignInPolicy, error) {
	if input.JoinMode != identitybiz.JoinInviteOnly && input.JoinMode != identitybiz.JoinSSO || input.SessionHours < 1 || input.SessionHours > 720 {
		return identitybiz.SignInPolicy{}, invalid("invalid_sign_in_policy", "加入方式须为 invite_only 或 sso，会话时长须为 1 至 720 小时")
	}
	var result identitybiz.SignInPolicy
	err := s.writeSignInSettings(ctx, actor, sessionToken, func(tx *sql.Tx) error {
		before, err := loadSignInPolicy(ctx, tx, actor.TenantID())
		if err != nil {
			return err
		}
		if before.Revision != input.ExpectedRevision {
			return conflict("stale_sign_in_policy", "登录策略已更新，请刷新后重试")
		}
		result = identitybiz.SignInPolicy{PasswordEnabled: input.PasswordEnabled, JoinMode: input.JoinMode,
			SessionHours: input.SessionHours, Revision: before.Revision + 1}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_sign_in_policies (tenant_id,password_enabled,join_mode,session_hours,revision)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT (tenant_id) DO UPDATE SET password_enabled=excluded.password_enabled,
			join_mode=excluded.join_mode,session_hours=excluded.session_hours,revision=excluded.revision,updated_at=statement_timestamp()`,
			actor.TenantID(), result.PasswordEnabled, result.JoinMode, result.SessionHours, result.Revision); err != nil {
			return err
		}
		if err := requireOtherSignInMethod(ctx, tx, actor.TenantID(), uuid.Nil); err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, actor.TenantID(), actor.MemberID(), requestID, "sign_in_policy_updated", nil,
			map[string]any{"passwordEnabled": result.PasswordEnabled, "joinMode": result.JoinMode, "sessionHours": result.SessionHours})
	})
	return result, err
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
		result.Password = policy.PasswordEnabled && slices.Contains(platform.AllowedMethods, identitybiz.SignInMethodPassword)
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
