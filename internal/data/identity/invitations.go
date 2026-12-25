package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	InvitationTokenPrefix    = "ones_invite_"
	invitationMailTemplate   = "invitation"
	invitationMaxTargets     = 50
	invitationMaxRoleGrants  = 20
	invitationDailyMailLimit = 200
	invitationPageDefault    = 50
	invitationPageMax        = 100
)

type sealedInvitationPayload struct {
	Template         string `json:"template"`
	Target           string `json:"target"`
	OrganizationName string `json:"organizationName"`
	InviterName      string `json:"inviterName"`
	URL              string `json:"url"`
}

type tenantInvitationCursor struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    uuid.UUID  `json:"id"`
}

func invalidInvitation() error {
	return errs.NotFound("invalid_invitation", "邀请链接无效、已使用或已过期")
}

func invitationNotFound() error {
	return errs.Concealed("invitation_not_found", "邀请不存在或无法访问")
}

func invitationNotOpen() error {
	return conflict("invitation_not_open", "该邀请已结束或已过期")
}

func invitationContactRequired() error {
	return errs.Forbidden("invitation_contact_required", "当前账号未验证该邀请对应的邮箱")
}

func alreadyTenantMember(target string) error {
	if target == "" {
		return conflict("already_tenant_member", "当前账号已是该组织的成员")
	}
	return errs.Conflict("already_tenant_member", fmt.Sprintf("邮箱 %s 已是当前组织成员", target)).
		WithDetails(map[string]any{"target": target})
}

func invitationPending(target string) error {
	return errs.Conflict("invitation_pending", fmt.Sprintf("邮箱 %s 已有待处理的邀请", target)).
		WithDetails(map[string]any{"target": target})
}

func invitationDailyLimitExceeded() error {
	return errs.TooManyRequests("invitation_rate_limited", "今日组织邀请邮件发送次数已达上限，请明天再试")
}

func invitationResendRateLimited() error {
	return errs.TooManyRequests("invitation_resend_rate_limited", "请稍后再重新发送邀请")
}

func invalidInvitationCursor() error {
	return invalid("invalid_cursor", "邀请列表的分页标识无效")
}

func validAccountOrigin(origin string) bool {
	if origin == "" || hasHeaderControl(origin) {
		return false
	}
	parsed, err := url.Parse(origin)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") &&
		parsed.Host != "" && parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == "" && parsed.User == nil
}

func maskInvitationEmail(target string) string {
	local, domain, ok := strings.Cut(target, "@")
	if !ok || domain == "" {
		return "***"
	}
	runes := []rune(local)
	if len(runes) <= 1 {
		return "***@" + domain
	}
	return string(runes[0]) + "***@" + domain
}

func tenantInvitationCursorScope(tenantID string) string {
	digest := sha256.Sum256([]byte("tenant_invitations\x00" + tenantID))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func decodeTenantInvitationCursor(cursor, scope string) (tenantInvitationCursor, error) {
	if cursor == "" {
		return tenantInvitationCursor{}, nil
	}
	if len(cursor) > 512 {
		return tenantInvitationCursor{}, invalidInvitationCursor()
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return tenantInvitationCursor{}, invalidInvitationCursor()
	}
	var position tenantInvitationCursor
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope ||
		position.At == nil || position.At.IsZero() || position.ID == uuid.Nil {
		return tenantInvitationCursor{}, invalidInvitationCursor()
	}
	return position, nil
}

func normalizeInvitationTargets(raw []string) ([]string, error) {
	if len(raw) == 0 || len(raw) > invitationMaxTargets {
		return nil, invalid("invalid_invitation_targets", "单次邀请须提供 1 至 50 个邮箱地址")
	}
	seen := make(map[string]struct{}, len(raw))
	targets := make([]string, 0, len(raw))
	for _, value := range raw {
		normalized, ok := identitybiz.NormalizeContact("email", value)
		if !ok {
			return nil, invalid("invalid_invitation_target", "请输入有效的邮箱地址")
		}
		if _, dup := seen[normalized]; dup {
			return nil, invalid("invalid_invitation_targets", "邀请邮箱列表不能包含重复地址")
		}
		seen[normalized] = struct{}{}
		targets = append(targets, normalized)
	}
	return targets, nil
}

func normalizeInvitationRoleGrants(raw []identitybiz.InvitationRoleGrant) ([]identitybiz.InvitationRoleGrant, error) {
	if len(raw) > invitationMaxRoleGrants {
		return nil, invalid("invalid_invitation_role_grants", "单次邀请最多附加 20 条角色授权")
	}
	grants := make([]identitybiz.InvitationRoleGrant, 0, len(raw))
	seenSpaces := make(map[string]struct{})
	seenProjects := make(map[string]struct{})
	for _, item := range raw {
		spaceID := strings.TrimSpace(item.SpaceID)
		projectID := strings.TrimSpace(item.ProjectID)
		role := strings.TrimSpace(item.Role)
		if (spaceID == "") == (projectID == "") {
			return nil, invalid("invalid_invitation_role_grant", "每条角色授权须且仅须指定一个空间或项目")
		}
		if spaceID != "" {
			if !configIdentifier.MatchString(spaceID) || (role != "admin" && role != "member") {
				return nil, invalid("invalid_invitation_role_grant", "空间角色授权须指定有效空间和 admin 或 member 角色")
			}
			if _, dup := seenSpaces[spaceID]; dup {
				return nil, invalid("invalid_invitation_role_grants", "不能对同一空间重复授权")
			}
			seenSpaces[spaceID] = struct{}{}
			grants = append(grants, identitybiz.InvitationRoleGrant{SpaceID: spaceID, Role: role})
			continue
		}
		if !configIdentifier.MatchString(projectID) || (role != "admin" && role != "editor" && role != "viewer") {
			return nil, invalid("invalid_invitation_role_grant", "项目角色授权须指定有效项目和 admin、editor 或 viewer 角色")
		}
		if _, dup := seenProjects[projectID]; dup {
			return nil, invalid("invalid_invitation_role_grants", "不能对同一项目重复授权")
		}
		seenProjects[projectID] = struct{}{}
		grants = append(grants, identitybiz.InvitationRoleGrant{ProjectID: projectID, Role: role})
	}
	return grants, nil
}

const tenantInvitationsListSQL = `SELECT i.id::text, i.target, i.role_grants, i.invited_by_member_id,
	COALESCE(m.name, u.nickname, u.name),
	CASE
		WHEN i.accepted_at IS NOT NULL THEN 'accepted'
		WHEN i.declined_at IS NOT NULL THEN 'declined'
		WHEN i.revoked_at IS NOT NULL THEN 'revoked'
		WHEN i.expires_at <= statement_timestamp() THEN 'expired'
		ELSE 'pending'
	END,
	i.created_at, i.expires_at
	FROM tenant_invitations i
	JOIN tenant_members m ON (m.tenant_id, m.id) = (i.tenant_id, i.invited_by_member_id)
	LEFT JOIN users u ON u.id = m.user_id
	WHERE i.tenant_id = $1
		AND ($2::timestamptz IS NULL OR (i.created_at, i.id) < ($2, $3::uuid))
	ORDER BY i.created_at DESC, i.id DESC
	LIMIT $4`

func scanTenantInvitation(row platformdb.RowScanner) (identitybiz.TenantInvitation, error) {
	var item identitybiz.TenantInvitation
	var rawGrants []byte
	if err := row.Scan(&item.ID, &item.Target, &rawGrants, &item.InvitedBy.ID, &item.InvitedBy.Name,
		&item.Status, &item.CreatedAt, &item.ExpiresAt); err != nil {
		return identitybiz.TenantInvitation{}, err
	}
	if err := json.Unmarshal(rawGrants, &item.RoleGrants); err != nil {
		return identitybiz.TenantInvitation{}, err
	}
	item.RoleGrants = sliceOrEmpty(item.RoleGrants)
	item.CreatedAt = item.CreatedAt.UTC()
	item.ExpiresAt = item.ExpiresAt.UTC()
	return item, nil
}

// TenantInvitations lists invitations for the caller's organization newest first
// using a tenant-scoped keyset cursor.
func (s *Service) TenantInvitations(ctx context.Context, actor authz.Subject, query identitybiz.TenantInvitationListQuery) (identitybiz.TenantInvitationPage, error) {
	if actor.Kind() != authz.Member {
		return identitybiz.TenantInvitationPage{}, tenantAdminRequired()
	}
	limit := query.Limit
	if limit == 0 {
		limit = invitationPageDefault
	}
	if limit < 1 || limit > invitationPageMax {
		return identitybiz.TenantInvitationPage{}, invalid("invalid_limit", "分页大小须为 1 至 100")
	}
	scope := tenantInvitationCursorScope(actor.TenantID())
	position, err := decodeTenantInvitationCursor(query.Cursor, scope)
	if err != nil {
		return identitybiz.TenantInvitationPage{}, err
	}
	var cursorID *uuid.UUID
	if position.At != nil {
		cursorID = &position.ID
	}
	var page identitybiz.TenantInvitationPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, tenantInvitationsListSQL, actor.TenantID(), position.At, cursorID, limit+1)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanTenantInvitation)
		if err != nil {
			return err
		}
		page.Items = sliceOrEmpty(items)
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			lastID, err := uuid.Parse(last.ID)
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(tenantInvitationCursor{Scope: scope, At: &last.CreatedAt, ID: lastID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
		}
		return nil
	})
	return page, err
}

func (s *Service) queueInvitationMailTx(ctx context.Context, tx *sql.Tx, target, orgName, inviterName, link string, expiresAt time.Time) error {
	messageID, err := platformid.NewUUIDv7()
	if err != nil {
		return err
	}
	rawPayload, err := json.Marshal(sealedInvitationPayload{
		Template:         invitationMailTemplate,
		Target:           target,
		OrganizationName: orgName,
		InviterName:      inviterName,
		URL:              link,
	})
	if err != nil {
		return err
	}
	sealedPayload, err := s.secrets.seal(identityMessageSealScope(messageID), string(rawPayload))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO identity_messages
		(id,target,template,payload_sealed,next_attempt_at,created_at,expires_at)
		VALUES ($1,$2,$3,$4,statement_timestamp(),statement_timestamp(),$5)`,
		messageID, target, invitationMailTemplate, sealedPayload, expiresAt)
	return err
}

func countOrganizationInvitationMails24hTx(ctx context.Context, tx *sql.Tx, tenantID string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM identity_audit_events
		WHERE tenant_id=$1 AND action IN ('invitation_created','invitation_resent')
		AND occurred_at>statement_timestamp()-interval '24 hours'`, tenantID).Scan(&count)
	return count, err
}

// CreateTenantInvitations creates invitations for 1..50 targets atomically and
// queues sealed invitation emails. Expired invitations for a target are replaced.
func (s *Service) CreateTenantInvitations(ctx context.Context, actor authz.Subject, requestID, accountOrigin string, input identitybiz.CreateTenantInvitationsInput) ([]identitybiz.TenantInvitation, error) {
	if s.secrets == nil {
		return nil, identityKeyRequired()
	}
	if actor.Kind() != authz.Member {
		return nil, tenantAdminRequired()
	}
	targets, err := normalizeInvitationTargets(input.Targets)
	if err != nil {
		return nil, err
	}
	grants, err := normalizeInvitationRoleGrants(input.RoleGrants)
	if err != nil {
		return nil, err
	}
	if !validAccountOrigin(accountOrigin) {
		return nil, errors.New("identity: invalid account origin")
	}
	if len(grants) != 0 && s.invitationRoles == nil {
		return nil, errors.New("identity: invitation roles are not configured")
	}
	grantsJSON, err := json.Marshal(grants)
	if err != nil {
		return nil, err
	}
	tenantID := actor.TenantID()
	var items []identitybiz.TenantInvitation
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		for _, grant := range grants {
			if err := s.invitationRoles.AuthorizeInvitationRoleGrantTx(ctx, tx, actor, grant); err != nil {
				return err
			}
		}
		dailyCount, err := countOrganizationInvitationMails24hTx(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if dailyCount+len(targets) > invitationDailyMailLimit {
			return invitationDailyLimitExceeded()
		}
		var existingTarget string
		err = tx.QueryRowContext(ctx, `SELECT candidate.target FROM unnest($2::text[]) AS candidate(target)
			WHERE EXISTS (
				SELECT 1 FROM tenant_members m
				WHERE m.tenant_id=$1 AND m.kind='human'
					AND (lower(m.work_email)=candidate.target
						OR EXISTS (
							SELECT 1 FROM account_contacts c
							WHERE c.user_id=m.user_id AND (c.kind,c.normalized_value)=('email',candidate.target)
								AND c.verified_at IS NOT NULL
						))
			)
			ORDER BY candidate.target COLLATE "C" LIMIT 1`, tenantID, targets).Scan(&existingTarget)
		if err == nil {
			return alreadyTenantMember(existingTarget)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var pendingTarget string
		err = tx.QueryRowContext(ctx, `SELECT target FROM tenant_invitations
			WHERE tenant_id=$1 AND target=ANY($2::text[])
				AND accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL
				AND expires_at>statement_timestamp()
			ORDER BY target COLLATE "C" LIMIT 1`, tenantID, targets).Scan(&pendingTarget)
		if err == nil {
			return invitationPending(pendingTarget)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// Replace any expired unclosed rows so the partial unique index admits fresh invitations.
		if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_invitations
			WHERE tenant_id=$1 AND target=ANY($2::text[])
				AND accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL
				AND expires_at<=statement_timestamp()`, tenantID, targets); err != nil {
			return err
		}
		var orgName, inviterName string
		if err := tx.QueryRowContext(ctx, `SELECT t.name, COALESCE(m.name, u.nickname, u.name)
			FROM tenants t
			JOIN tenant_members m ON (m.tenant_id, m.id) = (t.id, $2)
			LEFT JOIN users u ON u.id = m.user_id
			WHERE t.id = $1`, tenantID, actor.MemberID()).Scan(&orgName, &inviterName); err != nil {
			return err
		}
		created := make([]identitybiz.TenantInvitation, 0, len(targets))
		for _, target := range targets {
			invitationID, err := platformid.NewUUIDv7()
			if err != nil {
				return err
			}
			token := newOpaqueCredential(InvitationTokenPrefix)
			digest := sha256.Sum256([]byte(token))
			var createdAt, expiresAt time.Time
			if err := tx.QueryRowContext(ctx, `INSERT INTO tenant_invitations
				(tenant_id,id,target,role_grants,invited_by_member_id,digest,created_at,expires_at)
				VALUES ($1,$2,$3,$4,$5,$6,statement_timestamp(),statement_timestamp()+interval '7 days')
				RETURNING created_at,expires_at`,
				tenantID, invitationID, target, string(grantsJSON), actor.MemberID(), digest[:]).
				Scan(&createdAt, &expiresAt); err != nil {
				return err
			}
			if err := s.queueInvitationMailTx(ctx, tx, target, orgName, inviterName, conf.InvitationURL(accountOrigin, token), expiresAt); err != nil {
				return err
			}
			if err := appendIdentityAudit(ctx, tx, tenantID, actor.MemberID(), requestID, "invitation_created", nil,
				map[string]any{"invitationId": invitationID.String(), "target": target}); err != nil {
				return err
			}
			created = append(created, identitybiz.TenantInvitation{
				ID:         invitationID.String(),
				Target:     target,
				RoleGrants: grants,
				InvitedBy:  identitybiz.TenantInvitationActor{ID: actor.MemberID(), Name: inviterName},
				Status:     identitybiz.InvitationStatusPending,
				CreatedAt:  createdAt.UTC(),
				ExpiresAt:  expiresAt.UTC(),
			})
		}
		items = created
		return nil
	})
	return items, err
}

// ResendTenantInvitation replaces the invitation's token digest and extends
// expiry to seven days from now, enforcing a 60-second cooldown and daily cap.
func (s *Service) ResendTenantInvitation(ctx context.Context, actor authz.Subject, requestID, accountOrigin, rawID string) (identitybiz.TenantInvitation, error) {
	if s.secrets == nil {
		return identitybiz.TenantInvitation{}, identityKeyRequired()
	}
	if actor.Kind() != authz.Member {
		return identitybiz.TenantInvitation{}, tenantAdminRequired()
	}
	if !validAccountOrigin(accountOrigin) {
		return identitybiz.TenantInvitation{}, errors.New("identity: invalid account origin")
	}
	invitationID, err := uuid.Parse(rawID)
	if err != nil {
		return identitybiz.TenantInvitation{}, invitationNotFound()
	}
	tenantID := actor.TenantID()
	var result identitybiz.TenantInvitation
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		var target, inviterID, inviterName, orgName string
		var rawGrants []byte
		var createdAt time.Time
		var open, cooldown bool
		err := tx.QueryRowContext(ctx, `SELECT i.target, i.role_grants, i.invited_by_member_id,
			COALESCE(m.name, u.nickname, u.name), t.name, i.created_at,
			i.accepted_at IS NULL AND i.declined_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > statement_timestamp(),
			i.expires_at > statement_timestamp() + interval '7 days' - interval '60 seconds'
			FROM tenant_invitations i
			JOIN tenants t ON t.id = i.tenant_id
			JOIN tenant_members m ON (m.tenant_id, m.id) = (i.tenant_id, i.invited_by_member_id)
			LEFT JOIN users u ON u.id = m.user_id
			WHERE (i.tenant_id, i.id) = ($1, $2)
			FOR UPDATE OF i`, tenantID, invitationID).
			Scan(&target, &rawGrants, &inviterID, &inviterName, &orgName, &createdAt, &open, &cooldown)
		if errors.Is(err, sql.ErrNoRows) {
			return invitationNotFound()
		}
		if err != nil {
			return err
		}
		if !open {
			return invitationNotOpen()
		}
		if cooldown {
			return invitationResendRateLimited()
		}
		dailyCount, err := countOrganizationInvitationMails24hTx(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if dailyCount >= invitationDailyMailLimit {
			return invitationDailyLimitExceeded()
		}
		var grants []identitybiz.InvitationRoleGrant
		if err := json.Unmarshal(rawGrants, &grants); err != nil {
			return err
		}
		token := newOpaqueCredential(InvitationTokenPrefix)
		digest := sha256.Sum256([]byte(token))
		var newExpiresAt time.Time
		if err := tx.QueryRowContext(ctx, `UPDATE tenant_invitations
			SET digest=$3, expires_at=statement_timestamp()+interval '7 days'
			WHERE (tenant_id, id)=($1, $2)
			RETURNING expires_at`, tenantID, invitationID, digest[:]).Scan(&newExpiresAt); err != nil {
			return err
		}
		if err := s.queueInvitationMailTx(ctx, tx, target, orgName, inviterName, conf.InvitationURL(accountOrigin, token), newExpiresAt); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, tenantID, actor.MemberID(), requestID, "invitation_resent", nil,
			map[string]any{"invitationId": invitationID.String(), "target": target}); err != nil {
			return err
		}
		result = identitybiz.TenantInvitation{
			ID:         invitationID.String(),
			Target:     target,
			RoleGrants: sliceOrEmpty(grants),
			InvitedBy:  identitybiz.TenantInvitationActor{ID: inviterID, Name: inviterName},
			Status:     identitybiz.InvitationStatusPending,
			CreatedAt:  createdAt.UTC(),
			ExpiresAt:  newExpiresAt.UTC(),
		}
		return nil
	})
	return result, err
}

// RevokeTenantInvitation closes an open invitation so it can no longer be inspected or accepted.
func (s *Service) RevokeTenantInvitation(ctx context.Context, actor authz.Subject, requestID, rawID string) error {
	if actor.Kind() != authz.Member {
		return tenantAdminRequired()
	}
	invitationID, err := uuid.Parse(rawID)
	if err != nil {
		return invitationNotFound()
	}
	tenantID := actor.TenantID()
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		if err := requireTenantManagement(ctx, tx, actor); err != nil {
			return err
		}
		var target string
		var open bool
		err := tx.QueryRowContext(ctx, `SELECT target,
			accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL AND expires_at > statement_timestamp()
			FROM tenant_invitations WHERE (tenant_id, id)=($1, $2) FOR UPDATE`, tenantID, invitationID).Scan(&target, &open)
		if errors.Is(err, sql.ErrNoRows) {
			return invitationNotFound()
		}
		if err != nil {
			return err
		}
		if !open {
			return invitationNotOpen()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_invitations
			SET revoked_at=GREATEST(statement_timestamp(), created_at)
			WHERE (tenant_id, id)=($1, $2)`, tenantID, invitationID); err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, tenantID, actor.MemberID(), requestID, "invitation_revoked", nil,
			map[string]any{"invitationId": invitationID.String(), "target": target})
	})
}

const activeInviterAdminSQL = `EXISTS (
	SELECT 1 FROM tenant_admins a
	JOIN tenant_members im ON (im.tenant_id, im.id) = (a.tenant_id, a.member_id)
	LEFT JOIN users iu ON iu.id = im.user_id
	WHERE (a.tenant_id, a.member_id) = ($1, $2)
		AND im.disabled_at IS NULL AND im.left_at IS NULL
		AND (im.user_id IS NULL OR iu.status = 'active')
)`

// InspectInvitation checks a raw invitation token anonymously and returns only
// the organization name, masked email target, and expiry time.
func (s *Service) InspectInvitation(ctx context.Context, token string) (identitybiz.InvitationInspection, error) {
	if !validOpaqueCredential(token, InvitationTokenPrefix) {
		return identitybiz.InvitationInspection{}, invalidInvitation()
	}
	digest := sha256.Sum256([]byte(token))
	var orgName, target string
	var expiresAt time.Time
	err := s.tx.DB().QueryRowContext(ctx, `SELECT t.name, i.target, i.expires_at
		FROM tenant_invitations i
		JOIN tenants t ON t.id = i.tenant_id
		WHERE i.digest = $1
			AND i.accepted_at IS NULL AND i.declined_at IS NULL AND i.revoked_at IS NULL
			AND i.expires_at > statement_timestamp()
			AND EXISTS (
				SELECT 1 FROM tenant_admins a
				JOIN tenant_members im ON (im.tenant_id, im.id) = (a.tenant_id, a.member_id)
				LEFT JOIN users iu ON iu.id = im.user_id
				WHERE (a.tenant_id, a.member_id) = (i.tenant_id, i.invited_by_member_id)
					AND im.disabled_at IS NULL AND im.left_at IS NULL
					AND (im.user_id IS NULL OR iu.status = 'active')
			)`, digest[:]).Scan(&orgName, &target, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.InvitationInspection{}, invalidInvitation()
	}
	if err != nil {
		return identitybiz.InvitationInspection{}, err
	}
	return identitybiz.InvitationInspection{
		Organization: identitybiz.InvitationInspectOrganization{Name: orgName},
		Target:       maskInvitationEmail(target),
		ExpiresAt:    expiresAt.UTC(),
	}, nil
}

// AccountInvitations returns open invitations addressed to any verified email
// contact of the signed-in personal account.
func (s *Service) AccountInvitations(ctx context.Context, accountToken string) ([]identitybiz.AccountInvitation, error) {
	if !validOpaqueCredential(accountToken, AccountSessionTokenPrefix) {
		return nil, invalidAccountSession()
	}
	digest := sha256.Sum256([]byte(accountToken))
	var result []identitybiz.AccountInvitation
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		session, err := scanAccountSession(tx.QueryRowContext(ctx, resolvedAccountSessionSQL, digest[:]))
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT i.id::text, t.id, t.name, COALESCE(m.name, iu.nickname, iu.name), i.expires_at
			FROM tenant_invitations i
			JOIN tenants t ON t.id = i.tenant_id
			JOIN tenant_members m ON (m.tenant_id, m.id) = (i.tenant_id, i.invited_by_member_id)
			LEFT JOIN users iu ON iu.id = m.user_id
			JOIN account_contacts c ON (c.kind, c.normalized_value) = ('email', i.target)
			WHERE c.user_id = $1 AND c.verified_at IS NOT NULL
				AND i.accepted_at IS NULL AND i.declined_at IS NULL AND i.revoked_at IS NULL
				AND i.expires_at > statement_timestamp()
				AND EXISTS (
					SELECT 1 FROM tenant_admins a
					WHERE (a.tenant_id, a.member_id) = (i.tenant_id, i.invited_by_member_id)
				)
				AND m.disabled_at IS NULL AND m.left_at IS NULL
				AND (m.user_id IS NULL OR iu.status = 'active')
			ORDER BY i.created_at DESC, i.id DESC`, session.UserID)
		if err != nil {
			return err
		}
		result, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (identitybiz.AccountInvitation, error) {
			var item identitybiz.AccountInvitation
			err := row.Scan(&item.ID, &item.Organization.ID, &item.Organization.Name, &item.InviterName, &item.ExpiresAt)
			item.ExpiresAt = item.ExpiresAt.UTC()
			return item, err
		})
		return err
	})
	return result, err
}

// AcceptAccountInvitation attaches the signed-in personal account to the inviting
// organization in one transaction using the directory -> member -> account lock order.
func (s *Service) AcceptAccountInvitation(ctx context.Context, accountToken, requestID, rawInvitationID string) (identitybiz.AcceptedInvitation, error) {
	session, err := s.ResolveAccountSession(ctx, accountToken)
	if err != nil {
		return identitybiz.AcceptedInvitation{}, err
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return identitybiz.AcceptedInvitation{}, invalidAccountSession()
	}
	invitationID, err := uuid.Parse(rawInvitationID)
	if err != nil {
		return identitybiz.AcceptedInvitation{}, invalidInvitation()
	}
	var tenantID string
	err = s.tx.DB().QueryRowContext(ctx, `SELECT tenant_id FROM tenant_invitations WHERE id=$1`, invitationID).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.AcceptedInvitation{}, invalidInvitation()
	}
	if err != nil {
		return identitybiz.AcceptedInvitation{}, err
	}
	var accepted identitybiz.AcceptedInvitation
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Keep the codebase's directory -> member -> account lock order.
		if err := lockTenantDirectory(ctx, tx, tenantID, true); err != nil {
			return err
		}
		var existingMemberID string
		var existingDisabled, existingLeft bool
		err := tx.QueryRowContext(ctx, `SELECT id, disabled_at IS NOT NULL, left_at IS NOT NULL
			FROM tenant_members WHERE (tenant_id, user_id)=($1, $2) FOR NO KEY UPDATE`,
			tenantID, userID).Scan(&existingMemberID, &existingDisabled, &existingLeft)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var active, personal bool
		err = tx.QueryRowContext(ctx, `SELECT status='active', managed_by_tenant_id IS NULL
			FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID).Scan(&active, &personal)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (!active || !personal)) {
			return invalidAccountSession()
		}
		if err != nil {
			return err
		}
		if err := requireAccountSession(ctx, tx, userID, accountToken, false); err != nil {
			return err
		}
		var target, inviterID string
		var rawGrants []byte
		var open bool
		err = tx.QueryRowContext(ctx, `SELECT target, invited_by_member_id, role_grants,
			accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL AND expires_at > statement_timestamp()
			FROM tenant_invitations WHERE (tenant_id, id)=($1, $2) FOR UPDATE`,
			tenantID, invitationID).Scan(&target, &inviterID, &rawGrants, &open)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !open) {
			return invalidInvitation()
		}
		if err != nil {
			return err
		}
		var inviterActive bool
		if err := tx.QueryRowContext(ctx, `SELECT `+activeInviterAdminSQL, tenantID, inviterID).Scan(&inviterActive); err != nil {
			return err
		}
		if !inviterActive {
			return invalidInvitation()
		}
		var hasContact bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM account_contacts
			WHERE user_id=$1 AND (kind, normalized_value)=('email', $2) AND verified_at IS NOT NULL
		)`, userID, target).Scan(&hasContact); err != nil {
			return err
		}
		if !hasContact {
			return invitationContactRequired()
		}
		// Read the organization's join policy explicitly; invitations are permitted in both modes.
		policy, err := loadSignInPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if policy.JoinMode != identitybiz.JoinInviteOnly && policy.JoinMode != identitybiz.JoinSSO {
			return invalidInvitation()
		}
		if existingMemberID != "" {
			if existingDisabled || existingLeft {
				return memberIdentityNotBound()
			}
			return alreadyTenantMember("")
		}
		memberID, err := platformid.NewString()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id) VALUES ($1, $2, $3)`,
			tenantID, memberID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_invitations
			SET accepted_at=statement_timestamp(), accepted_member_id=$3
			WHERE (tenant_id, id)=($1, $2)`, tenantID, invitationID, memberID); err != nil {
			return err
		}
		roles := identitybiz.AcceptedInvitationRoles{TenantID: tenantID, InvitationID: invitationID, InviterMemberID: inviterID, MemberID: memberID}
		if err := json.Unmarshal(rawGrants, &roles.Grants); err != nil {
			return err
		}
		if len(roles.Grants) != 0 {
			if s.invitationRoles == nil {
				return errors.New("identity: invitation roles are not configured")
			}
			if err := s.invitationRoles.QueueInvitationRolesTx(ctx, tx, roles); err != nil {
				return err
			}
		}
		member, err := loadTenantDirectoryMember(ctx, tx, tenantID, memberID)
		if err != nil {
			return err
		}
		self, err := authz.NewMemberSubject(tenantID, memberID)
		if err != nil {
			return err
		}
		if err := appendTenantMemberAudit(ctx, tx, self, requestID, member, "provisioned", []string{"status"}); err != nil {
			return err
		}
		if err := appendIdentityAudit(ctx, tx, tenantID, memberID, requestID, "invitation_accepted", nil, map[string]any{
			"invitationId":      invitationID.String(),
			"memberId":          memberID,
			"invitedByMemberId": inviterID,
			"target":            target,
		}); err != nil {
			return err
		}
		accepted = identitybiz.AcceptedInvitation{TenantID: tenantID, MemberID: memberID}
		return nil
	})
	return accepted, err
}

// DeclineAccountInvitation marks an open invitation declined by the invited
// account after verifying ownership of the target email contact.
func (s *Service) DeclineAccountInvitation(ctx context.Context, accountToken, requestID, rawInvitationID string) error {
	session, err := s.ResolveAccountSession(ctx, accountToken)
	if err != nil {
		return err
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return invalidAccountSession()
	}
	invitationID, err := uuid.Parse(rawInvitationID)
	if err != nil {
		return invalidInvitation()
	}
	var tenantID string
	err = s.tx.DB().QueryRowContext(ctx, `SELECT tenant_id FROM tenant_invitations WHERE id=$1`, invitationID).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidInvitation()
	}
	if err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
			return err
		}
		var active, personal bool
		err := tx.QueryRowContext(ctx, `SELECT status='active', managed_by_tenant_id IS NULL
			FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID).Scan(&active, &personal)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (!active || !personal)) {
			return invalidAccountSession()
		}
		if err != nil {
			return err
		}
		if err := requireAccountSession(ctx, tx, userID, accountToken, false); err != nil {
			return err
		}
		var target string
		var open bool
		err = tx.QueryRowContext(ctx, `SELECT target,
			accepted_at IS NULL AND declined_at IS NULL AND revoked_at IS NULL AND expires_at > statement_timestamp()
			FROM tenant_invitations WHERE (tenant_id, id)=($1, $2) FOR UPDATE`,
			tenantID, invitationID).Scan(&target, &open)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !open) {
			return invalidInvitation()
		}
		if err != nil {
			return err
		}
		var hasContact bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM account_contacts
			WHERE user_id=$1 AND (kind, normalized_value)=('email', $2) AND verified_at IS NOT NULL
		)`, userID, target).Scan(&hasContact); err != nil {
			return err
		}
		if !hasContact {
			return invitationContactRequired()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_invitations
			SET declined_at=statement_timestamp()
			WHERE (tenant_id, id)=($1, $2)`, tenantID, invitationID); err != nil {
			return err
		}
		return appendIdentityAudit(ctx, tx, tenantID, "", requestID, "invitation_declined", nil, map[string]any{
			"invitationId": invitationID.String(),
			"target":       target,
		})
	})
}
