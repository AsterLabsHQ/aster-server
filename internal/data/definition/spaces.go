package definition

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

func scanSpace(row scanner) (definitionbiz.Space, error) {
	var space definitionbiz.Space
	err := row.Scan(&space.ID, &space.Name, &space.Role, &space.IconKey, &space.LifecycleRevision)
	return space, err
}

func spaceAccess(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string, write bool) (definitionbiz.Space, error) {
	if actor.IsApplication() {
		return definitionbiz.Space{}, applicationOperationForbidden()
	}
	if write {
		var locked string
		err := tx.QueryRowContext(ctx, `SELECT s.id FROM spaces s WHERE (s.tenant_id,s.id)=($1,$2) AND s.deleted_at IS NULL
			AND EXISTS (SELECT 1 FROM space_effective_members m WHERE (m.tenant_id,m.space_id,m.member_id)=(s.tenant_id,s.id,$3))
			FOR UPDATE OF s`, actor.TenantID(), spaceID, actor.MemberID()).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.Space{}, missing("space_not_found", "空间不存在或无法访问")
		}
		if err != nil {
			return definitionbiz.Space{}, err
		}
	}
	// A writer may have waited behind an organization or role change. Recheck
	// the effective role in a fresh statement while holding the space lock.
	space, err := scanSpace(tx.QueryRowContext(ctx, `SELECT s.id, s.name, m.role, s.icon_key, s.lifecycle_revision
		FROM active_spaces s JOIN space_effective_members m ON (m.tenant_id,m.space_id)=(s.tenant_id,s.id)
		WHERE (s.tenant_id,s.id,m.member_id)=($1,$2,$3)`, actor.TenantID(), spaceID, actor.MemberID()))
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	return space, err
}

func requireSpaceAdmin(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string, write bool) (definitionbiz.Space, error) {
	return requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "space.manage", write)
}

func requireSpaceAdminPair(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, sourceID, targetID string, write bool) (definitionbiz.Space, error) {
	if write && targetID < sourceID {
		target, err := requireSpaceAdmin(ctx, tx, actor, targetID, true)
		if err != nil {
			return definitionbiz.Space{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, sourceID, true); err != nil {
			return definitionbiz.Space{}, err
		}
		return target, nil
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, sourceID, write); err != nil {
		return definitionbiz.Space{}, err
	}
	return requireSpaceAdmin(ctx, tx, actor, targetID, write)
}

func requireScopedSpaceAdmin(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, permissionID string, write bool) (definitionbiz.Space, error) {
	if actor.Kind() == authz.Delegated {
		return definitionbiz.Space{}, &Error{Status: 401, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
	}
	if !configIdentifier.MatchString(spaceID) || actor.TenantID() == "" {
		return definitionbiz.Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	scope, err := authz.NewSpaceContext(tx, actor.Subject, actor.TenantID(), spaceID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return definitionbiz.Space{}, applicationOperationForbidden()
	}
	if err != nil {
		return definitionbiz.Space{}, err
	}
	space, err := spaceAccess(ctx, scope.Transaction(), actor, scope.SpaceID(), write)
	if err != nil {
		return definitionbiz.Space{}, err
	}
	if space.Role != "admin" {
		return definitionbiz.Space{}, forbidden("space_admin_required", "需要空间管理员权限")
	}
	return space, nil
}

func (s *Service) Spaces(ctx context.Context, actor definitionbiz.Actor) ([]definitionbiz.Space, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT s.id, s.name, m.role, s.icon_key, s.lifecycle_revision FROM active_spaces s JOIN space_effective_members m
		ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE s.tenant_id = $1 AND m.member_id = $2 ORDER BY s.name, s.id`, actor.TenantID(), actor.MemberID())
	return querySpaceRows(rows, err, scanSpace)
}

func (s *Service) CreateSpace(ctx context.Context, actor definitionbiz.Actor, name string, idempotencyKey ...string) (definitionbiz.Space, error) {
	name = strings.TrimSpace(name)
	if !configText(name, 120) {
		return definitionbiz.Space{}, invalid("invalid_space_name", "空间名称须为 1 至 120 字")
	}
	var key string
	if len(idempotencyKey) > 1 {
		return definitionbiz.Space{}, invalid("invalid_idempotency_key", "幂等键须为 1 至 128 个字母、数字、点、下划线或连字符")
	}
	if len(idempotencyKey) == 1 {
		key = idempotencyKey[0]
		if key != "" && !configIdentifier.MatchString(key) {
			return definitionbiz.Space{}, invalid("invalid_idempotency_key", "幂等键须为 1 至 128 个字母、数字、点、下划线或连字符")
		}
	}
	// Replays must see a successful prior creation after waiting for its key lock.
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.Space, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.Space{}, err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.Space{}, err
		}
		var requestHash [32]byte
		if key != "" {
			replay, hash, err := spaceCreationReplay(ctx, tx, actor, name, key)
			if err != nil {
				return definitionbiz.Space{}, err
			}
			requestHash = hash
			if replay.ID != "" {
				return replay, nil
			}
		}
		spaceID, err := platformid.NewString()
		if err != nil {
			return definitionbiz.Space{}, err
		}
		space := definitionbiz.Space{ID: spaceID, Name: name, Role: "admin", LifecycleRevision: 1}
		if err := insertSpace(ctx, tx, actor, space.ID, space.Name, key, requestHash); err != nil {
			return definitionbiz.Space{}, err
		}
		return space, nil
	})
}

func insertSpace(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, name, idempotencyKey string, requestHash [32]byte) error {
	var idempotencyMember, key, hash any
	if idempotencyKey != "" {
		idempotencyMember, key, hash = actor.MemberID(), idempotencyKey, requestHash[:]
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO spaces
		(tenant_id, id, name, creation_idempotency_member_id, creation_idempotency_key, creation_request_hash)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		actor.TenantID(), spaceID, name, idempotencyMember, key, hash); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_members (tenant_id, space_id, member_id, role)
		VALUES ($1, $2, $3, 'admin')`, actor.TenantID(), spaceID, actor.MemberID()); err != nil {
		return err
	}
	return writeSpaceAccessPolicy(ctx, tx, actor.TenantID(), spaceID, definitionbiz.SpaceAccessPolicy{Revision: 1, ApproverMemberIDs: []string{actor.MemberID()}})
}

func (s *Service) SpaceMembers(ctx context.Context, actor definitionbiz.Actor, spaceID string) ([]definitionbiz.SpaceMember, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.SpaceMember, error) {
		if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT roster.member_id, COALESCE(tm.name, u.nickname, u.name), roster.role FROM (
			SELECT member_id, role FROM space_effective_members WHERE (tenant_id,space_id)=($1,$2)
			UNION ALL
			SELECT direct.member_id, direct.role FROM space_members direct
			JOIN tenant_members member ON (member.tenant_id,member.id)=(direct.tenant_id,direct.member_id)
			LEFT JOIN users account ON account.id=member.user_id
			WHERE (direct.tenant_id,direct.space_id)=($1,$2)
			AND (member.disabled_at IS NOT NULL OR account.status <> 'active')
		) roster JOIN tenant_members tm ON (tm.tenant_id,tm.id)=($1,roster.member_id)
		LEFT JOIN users u ON u.id=tm.user_id ORDER BY COALESCE(tm.name, u.nickname, u.name), roster.member_id`, actor.TenantID(), spaceID)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.SpaceMember, error) {
			var member definitionbiz.SpaceMember
			err := row.Scan(&member.ID, &member.Name, &member.Role)
			return member, err
		})
	})
}

func (s *Service) SpaceMemberCandidates(ctx context.Context, actor definitionbiz.Actor, spaceID string) ([]definitionbiz.Member, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.Member, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT tm.id, COALESCE(tm.name, u.nickname, u.name) FROM tenant_members tm
			LEFT JOIN users u ON u.id = tm.user_id
			WHERE tm.tenant_id = $1 AND tm.disabled_at IS NULL AND NOT EXISTS (
				SELECT 1 FROM space_members m WHERE (m.tenant_id, m.space_id, m.member_id) = (tm.tenant_id, $2, tm.id)
			) ORDER BY COALESCE(tm.name, u.nickname, u.name), tm.id`, actor.TenantID(), spaceID)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.Member, error) {
			var member definitionbiz.Member
			err := row.Scan(&member.ID, &member.Name)
			return member, err
		})
	})
}

func (s *Service) SetSpaceMember(ctx context.Context, actor definitionbiz.Actor, spaceID, memberID, role string) (definitionbiz.SpaceMember, error) {
	if role != "admin" && role != "member" {
		return definitionbiz.SpaceMember{}, invalid("invalid_project_role_definition", "请选择空间管理员或成员")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceMember, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.SpaceMember{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
			return definitionbiz.SpaceMember{}, err
		}
		var member definitionbiz.SpaceMember
		var previousRole sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT tm.id, COALESCE(tm.name, u.nickname, u.name), m.role FROM tenant_members tm LEFT JOIN users u ON u.id = tm.user_id
			LEFT JOIN space_members m ON (m.tenant_id, m.space_id, m.member_id) = (tm.tenant_id, $2, tm.id)
			WHERE tm.tenant_id = $1 AND tm.id = $3 AND tm.disabled_at IS NULL`, actor.TenantID(), spaceID, memberID).Scan(&member.ID, &member.Name, &previousRole)
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.SpaceMember{}, missing("tenant_member_not_found", "组织成员不存在或无法访问")
		}
		if err != nil {
			return definitionbiz.SpaceMember{}, err
		}
		member.Role = role
		if previousRole.Valid && previousRole.String == role {
			return member, nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_members (tenant_id, space_id, member_id, role)
			VALUES ($1, $2, $3, $4) ON CONFLICT (tenant_id, space_id, member_id) DO UPDATE SET role = excluded.role`,
			actor.TenantID(), spaceID, memberID, role); err != nil {
			return definitionbiz.SpaceMember{}, err
		}
		if previousRole.String == "admin" {
			if err := requireAnyEffectiveSpaceAdmin(ctx, tx, actor.TenantID(), spaceID); err != nil {
				return definitionbiz.SpaceMember{}, err
			}
		}
		if err := appendSpaceMembershipChange(ctx, tx, actor, spaceID, memberID, previousRole.String, role); err != nil {
			return definitionbiz.SpaceMember{}, err
		}
		return member, nil
	})
}

func (s *Service) RemoveSpaceMember(ctx context.Context, actor definitionbiz.Actor, spaceID, memberID string) error {
	for {
		err := s.removeSpaceMember(ctx, actor, spaceID, memberID)
		if !errors.Is(err, errSpaceUserGroupLocksBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (s *Service) removeSpaceMember(ctx context.Context, actor definitionbiz.Actor, spaceID, memberID string) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
			return err
		}
		var role string
		err := tx.QueryRowContext(ctx, `SELECT role FROM space_members WHERE tenant_id = $1 AND space_id = $2 AND member_id = $3`,
			actor.TenantID(), spaceID, memberID).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.removeMemberFromSpaceUserGroups(ctx, tx, actor, spaceID, memberID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE tenant_id = $1 AND space_id = $2 AND member_id = $3`,
			actor.TenantID(), spaceID, memberID); err != nil {
			return err
		}
		if role == "admin" {
			if err := requireAnyEffectiveSpaceAdmin(ctx, tx, actor.TenantID(), spaceID); err != nil {
				return err
			}
		}
		return appendSpaceMembershipChange(ctx, tx, actor, spaceID, memberID, role, "")
	})
}

func requireAnyEffectiveSpaceAdmin(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) error {
	return requireEffectiveSpaceAdmin(ctx, tx, tenantID, spaceID, "")
}

func requireEffectiveSpaceAdmin(ctx context.Context, tx *sql.Tx, tenantID, spaceID, exceptMemberID string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_effective_members
		WHERE (tenant_id,space_id)=($1,$2) AND role='admin' AND ($3='' OR member_id<>$3))`,
		tenantID, spaceID, exceptMemberID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return conflict("last_space_admin", "空间至少需要保留一位管理员")
	}
	return nil
}

func appendSpaceMembershipChange(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, memberID, previousRole, role string) error {
	action := "role_changed"
	if previousRole == "" {
		action = "added"
	} else if role == "" {
		action = "removed"
	}
	data := map[string]any{"memberId": memberID, "action": action}
	if role != "" {
		data["role"] = role
	}
	return appendSpaceEvent(ctx, tx, actor, spaceID, "space.membership_updated",
		eventResource{Type: "space_member", ID: memberID}, clock.System().Now(), data,
		map[string]any{"memberId": memberID, "action": action, "previousRole": previousRole, "role": role})
}
