package definition

import (
	"context"
	"database/sql"
	"encoding/json"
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
		space, err := spaceAccess(ctx, tx, actor, spaceID, false)
		if err != nil {
			return nil, err
		}
		members, err := loadSpaceMembers(ctx, tx, actor.TenantID(), spaceID, "")
		if space.Role != "admin" {
			for i := range members {
				members[i].DirectRole, members[i].Departments = "", nil
			}
		}
		return members, err
	})
}

// loadSpaceMembers reads the members of a space, or one of them. A disabled
// member is listed only while they have a role of their own.
func loadSpaceMembers(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) ([]definitionbiz.SpaceMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT roster.member_id, COALESCE(tm.name, u.nickname, u.name), roster.role, tm.kind, roster.disabled,
			COALESCE(own.role, ''), COALESCE(inherited.departments, '[]'::jsonb) FROM (
			SELECT member_id, role, false AS disabled FROM space_effective_members WHERE (tenant_id,space_id)=($1,$2)
			UNION ALL
			SELECT direct.member_id, direct.role, true FROM space_members direct
			JOIN tenant_members member ON (member.tenant_id,member.id)=(direct.tenant_id,direct.member_id)
			LEFT JOIN users account ON account.id=member.user_id
			WHERE (direct.tenant_id,direct.space_id)=($1,$2)
			AND (member.disabled_at IS NOT NULL OR account.status <> 'active')
		) roster JOIN tenant_members tm ON (tm.tenant_id,tm.id)=($1,roster.member_id)
		LEFT JOIN users u ON u.id=tm.user_id
		LEFT JOIN space_members own ON (own.tenant_id,own.space_id,own.member_id)=($1,$2,roster.member_id)
		LEFT JOIN (
			SELECT source.member_id, jsonb_agg(jsonb_build_object('id',source.id,'name',source.name,'role',source.role)
				ORDER BY source.name, source.id) AS departments
			FROM (
				SELECT person.member_id, department.id, department.name,
					CASE WHEN bool_or(grant_rule.role='admin') THEN 'admin' ELSE 'member' END AS role
				FROM space_department_grants grant_rule
				JOIN tenant_departments department ON (department.tenant_id,department.id)=(grant_rule.tenant_id,grant_rule.department_id)
				JOIN tenant_department_ancestors lineage ON (lineage.tenant_id,lineage.ancestor_id)=(grant_rule.tenant_id,grant_rule.department_id)
				JOIN tenant_department_members person ON (person.tenant_id,person.department_id)=(lineage.tenant_id,lineage.descendant_id)
				WHERE (grant_rule.tenant_id,grant_rule.space_id)=($1,$2) AND ($3='' OR person.member_id=$3)
				GROUP BY person.member_id, department.id, department.name
			) source GROUP BY source.member_id
		) inherited ON inherited.member_id=roster.member_id
		WHERE $3='' OR roster.member_id=$3
		ORDER BY COALESCE(tm.name, u.nickname, u.name), roster.member_id`, tenantID, spaceID, memberID)
	return querySpaceRows(rows, err, func(row scanner) (definitionbiz.SpaceMember, error) {
		var member definitionbiz.SpaceMember
		var departments []byte
		err := row.Scan(&member.ID, &member.Name, &member.Role, &member.Kind, &member.Disabled, &member.DirectRole, &departments)
		if err == nil {
			err = json.Unmarshal(departments, &member.Departments)
		}
		return member, err
	})
}

func loadSpaceMember(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) (definitionbiz.SpaceMember, error) {
	members, err := loadSpaceMembers(ctx, tx, tenantID, spaceID, memberID)
	if err != nil {
		return definitionbiz.SpaceMember{}, err
	}
	if len(members) != 1 {
		return definitionbiz.SpaceMember{}, errors.New("the stored space member cannot be read")
	}
	return members[0], nil
}

func (s *Service) SpaceMemberCandidates(ctx context.Context, actor definitionbiz.Actor, spaceID string) ([]definitionbiz.Member, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.Member, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT tm.id, COALESCE(tm.name, u.nickname, u.name), tm.kind FROM tenant_members tm
			LEFT JOIN users u ON u.id = tm.user_id
			WHERE tm.tenant_id = $1 AND tm.disabled_at IS NULL AND NOT EXISTS (
				SELECT 1 FROM space_members m WHERE (m.tenant_id, m.space_id, m.member_id) = (tm.tenant_id, $2, tm.id)
			) ORDER BY COALESCE(tm.name, u.nickname, u.name), tm.id`, actor.TenantID(), spaceID)
		return querySpaceRows(rows, err, func(row scanner) (definitionbiz.Member, error) {
			var member definitionbiz.Member
			err := row.Scan(&member.ID, &member.Name, &member.Kind)
			return member, err
		})
	})
}

func spaceRoleRank(role string) int {
	switch role {
	case "member":
		return 1
	case "admin":
		return 2
	default:
		return 0
	}
}

func (s *Service) SetSpaceMember(ctx context.Context, actor definitionbiz.Actor, spaceID, memberID, role string) (definitionbiz.SpaceMember, error) {
	if spaceRoleRank(role) == 0 {
		return definitionbiz.SpaceMember{}, invalid("invalid_project_role_definition", "请选择空间管理员或成员")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceMember, error) {
		return s.setSpaceMemberTx(ctx, tx, actor, spaceID, memberID, role, false)
	})
}

func (s *Service) setSpaceMemberTx(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, memberID, role string, noDowngrade bool) (definitionbiz.SpaceMember, error) {
	if spaceRoleRank(role) == 0 {
		return definitionbiz.SpaceMember{}, invalid("invalid_project_role_definition", "请选择空间管理员或成员")
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return definitionbiz.SpaceMember{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return definitionbiz.SpaceMember{}, err
	}
	var previousRole sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT m.role FROM tenant_members tm
		LEFT JOIN space_members m ON (m.tenant_id, m.space_id, m.member_id) = (tm.tenant_id, $2, tm.id)
		WHERE tm.tenant_id = $1 AND tm.id = $3 AND tm.disabled_at IS NULL`, actor.TenantID(), spaceID, memberID).Scan(&previousRole)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.SpaceMember{}, missing("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	if err != nil {
		return definitionbiz.SpaceMember{}, err
	}
	if previousRole.Valid && (previousRole.String == role || (noDowngrade && spaceRoleRank(previousRole.String) >= spaceRoleRank(role))) {
		return loadSpaceMember(ctx, tx, actor.TenantID(), spaceID, memberID)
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
	return loadSpaceMember(ctx, tx, actor.TenantID(), spaceID, memberID)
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
			return requireNoInheritedSpaceRole(ctx, tx, actor.TenantID(), spaceID, memberID)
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

// requireNoInheritedSpaceRole refuses to report the removal of a member whom
// only a department grant keeps in the space.
func requireNoInheritedSpaceRole(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) error {
	var inherited bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_effective_members
		WHERE (tenant_id,space_id,member_id)=($1,$2,$3))`, tenantID, spaceID, memberID).Scan(&inherited)
	if err == nil && inherited {
		return conflict("space_member_inherited", "该成员通过部门授权加入空间，请调整部门授权或所在部门")
	}
	return err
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
	name, err := spaceMemberName(ctx, tx, actor.TenantID(), memberID)
	if err != nil {
		return err
	}
	return appendSpaceEvent(ctx, tx, actor, spaceID, "space.membership_updated",
		eventResource{Type: "space_member", ID: memberID, Name: name}, clock.System().Now(), data,
		map[string]any{"memberId": memberID, "action": action, "previousRole": previousRole, "role": role})
}
