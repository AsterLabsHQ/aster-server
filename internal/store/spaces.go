package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"ones.local/backend/internal/authz"
)

type Space struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Role              string `json:"role"`
	IconKey           string `json:"iconKey,omitempty"`
	LifecycleRevision int64  `json:"lifecycleRevision,omitempty"`
}

type SpaceMember struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func scanSpace(row scanner) (Space, error) {
	var space Space
	err := row.Scan(&space.ID, &space.Name, &space.Role, &space.IconKey, &space.LifecycleRevision)
	return space, err
}

func spaceAccess(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, write bool) (Space, error) {
	if actor.IsApplication() {
		return Space{}, applicationOperationForbidden()
	}
	if write {
		var locked string
		err := tx.QueryRowContext(ctx, `SELECT s.id FROM spaces s WHERE (s.tenant_id,s.id)=($1,$2) AND s.deleted_at IS NULL
			AND EXISTS (SELECT 1 FROM space_effective_members m WHERE (m.tenant_id,m.space_id,m.member_id)=(s.tenant_id,s.id,$3))
			FOR UPDATE OF s`, actor.TenantID, spaceID, actor.MemberID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return Space{}, missing("space_not_found", "空间不存在或无法访问")
		}
		if err != nil {
			return Space{}, err
		}
	}
	// A writer may have waited behind a role or organization change. Resolve
	// its effective role in a fresh statement while holding the space lock.
	space, err := scanSpace(tx.QueryRowContext(ctx, `SELECT s.id, s.name, m.role, s.icon_key, s.lifecycle_revision
		FROM active_spaces s JOIN space_effective_members m ON (m.tenant_id,m.space_id)=(s.tenant_id,s.id)
		WHERE (s.tenant_id,s.id,m.member_id)=($1,$2,$3)`, actor.TenantID, spaceID, actor.MemberID))
	if errors.Is(err, sql.ErrNoRows) {
		return Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	return space, err
}

func requireSpaceAdmin(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, write bool) (Space, error) {
	return requireScopedSpaceAdmin(ctx, tx, actor, spaceID, "space.manage", write)
}

func requireScopedSpaceAdmin(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, permissionID string, write bool) (Space, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		if actor.IsApplication() {
			return Space{}, invalidApplicationToken()
		}
		return Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	if !configIdentifier.MatchString(spaceID) {
		return Space{}, missing("space_not_found", "空间不存在或无法访问")
	}
	scope, err := authz.NewSpaceContext(tx, subject, actor.TenantID, spaceID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return Space{}, applicationOperationForbidden()
	}
	if err != nil {
		return Space{}, err
	}
	space, err := spaceAccess(ctx, scope.Transaction(), actor, scope.SpaceID(), write)
	if err != nil {
		return Space{}, err
	}
	if space.Role != "admin" {
		return Space{}, &Error{Code: "space_admin_required", Message: "需要空间管理员权限", Status: 403}
	}
	return space, nil
}

// Cross-space commands lock in ID order even when the source and target are reversed.
func requireSpaceAdminPair(ctx context.Context, tx *sql.Tx, actor Principal, sourceID, targetID string, write bool) (Space, error) {
	if write && targetID < sourceID {
		target, err := requireSpaceAdmin(ctx, tx, actor, targetID, true)
		if err != nil {
			return Space{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, sourceID, true); err != nil {
			return Space{}, err
		}
		return target, nil
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, sourceID, write); err != nil {
		return Space{}, err
	}
	return requireSpaceAdmin(ctx, tx, actor, targetID, write)
}

func lockSpacePair(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string, activeOnly bool) error {
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM spaces WHERE tenant_id = $1 AND id IN ($2, $3) AND (NOT $4::boolean OR deleted_at IS NULL)
		ORDER BY id COLLATE "C" FOR UPDATE`, tenantID, sourceID, targetID, activeOnly)
	if err != nil {
		return err
	}
	if len(ids) != 2 {
		return missing("space_not_found", "空间不存在或无法访问")
	}
	return nil
}

func (s *Store) Spaces(ctx context.Context, actor Principal) ([]Space, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	return queryRows(ctx, s.db, scanSpace, `SELECT s.id, s.name, m.role, s.icon_key, s.lifecycle_revision FROM active_spaces s JOIN space_effective_members m
		ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE s.tenant_id = $1 AND m.member_id = $2 ORDER BY s.name, s.id`, actor.TenantID, actor.MemberID)
}

func (s *Store) CreateSpace(ctx context.Context, actor Principal, name string) (Space, error) {
	name = strings.TrimSpace(name)
	if !configText(name, 120) {
		return Space{}, invalid("invalid_space_name", "空间名称须为 1 至 120 字")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Space{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return Space{}, err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return Space{}, err
	}
	space := Space{ID: uuid.NewString(), Name: name, Role: "admin", LifecycleRevision: 1}
	if err := insertSpace(ctx, tx, actor, space.ID, space.Name); err != nil {
		return Space{}, err
	}
	return space, tx.Commit()
}

func insertSpace(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, name string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, $3)`,
		actor.TenantID, spaceID, name); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_members (tenant_id, space_id, member_id, role)
		VALUES ($1, $2, $3, 'admin')`, actor.TenantID, spaceID, actor.MemberID); err != nil {
		return err
	}
	return writeSpaceAccessPolicy(ctx, tx, actor.TenantID, spaceID, SpaceAccessPolicy{Revision: 1, ApproverMemberIDs: []string{actor.MemberID}})
}

func (s *Store) SpaceMembers(ctx context.Context, actor Principal, spaceID string) ([]SpaceMember, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	members, err := queryRows(ctx, tx, func(row scanner) (SpaceMember, error) {
		var member SpaceMember
		err := row.Scan(&member.ID, &member.Name, &member.Role)
		return member, err
	}, `SELECT roster.member_id, COALESCE(tm.name, u.nickname, u.name), roster.role FROM (
			SELECT member_id, role FROM space_effective_members WHERE (tenant_id,space_id)=($1,$2)
			UNION ALL
			SELECT direct.member_id, direct.role FROM space_members direct
			JOIN tenant_members member ON (member.tenant_id,member.id)=(direct.tenant_id,direct.member_id)
			LEFT JOIN users account ON account.id=member.user_id
			WHERE (direct.tenant_id,direct.space_id)=($1,$2)
			AND (member.disabled_at IS NOT NULL OR account.status <> 'active')
		) roster JOIN tenant_members tm ON (tm.tenant_id,tm.id)=($1,roster.member_id)
		LEFT JOIN users u ON u.id=tm.user_id ORDER BY COALESCE(tm.name, u.nickname, u.name), roster.member_id`, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	return members, tx.Commit()
}

func (s *Store) SpaceMemberCandidates(ctx context.Context, actor Principal, spaceID string) ([]Member, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	members, err := queryRows(ctx, tx, scanMember, `SELECT tm.id, COALESCE(tm.name, u.nickname, u.name) FROM tenant_members tm
		LEFT JOIN users u ON u.id = tm.user_id
		WHERE tm.tenant_id = $1 AND tm.disabled_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM space_members m WHERE (m.tenant_id, m.space_id, m.member_id) = (tm.tenant_id, $2, tm.id)
		) ORDER BY COALESCE(tm.name, u.nickname, u.name), tm.id`, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	return members, tx.Commit()
}

func (s *Store) SetSpaceMember(ctx context.Context, actor Principal, spaceID, memberID, role string) (SpaceMember, error) {
	if role != "admin" && role != "member" {
		return SpaceMember{}, invalid("invalid_project_role_definition", "请选择空间管理员或成员")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceMember{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SpaceMember{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceMember{}, err
	}
	var member SpaceMember
	var previousRole sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT tm.id, COALESCE(tm.name, u.nickname, u.name), m.role FROM tenant_members tm LEFT JOIN users u ON u.id = tm.user_id
		LEFT JOIN space_members m ON (m.tenant_id, m.space_id, m.member_id) = (tm.tenant_id, $2, tm.id)
		WHERE tm.tenant_id = $1 AND tm.id = $3 AND tm.disabled_at IS NULL`, actor.TenantID, spaceID, memberID).Scan(&member.ID, &member.Name, &previousRole)
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceMember{}, missing("tenant_member_not_found", "组织成员不存在或无法访问")
	}
	if err != nil {
		return SpaceMember{}, err
	}
	member.Role = role
	if previousRole.Valid && previousRole.String == role {
		return member, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_members (tenant_id, space_id, member_id, role)
		VALUES ($1, $2, $3, $4) ON CONFLICT (tenant_id, space_id, member_id) DO UPDATE SET role = excluded.role`,
		actor.TenantID, spaceID, memberID, role); err != nil {
		return SpaceMember{}, err
	}
	if previousRole.String == "admin" {
		if err := requireAnyEffectiveSpaceAdmin(ctx, tx, actor.TenantID, spaceID); err != nil {
			return SpaceMember{}, err
		}
	}
	if err := appendSpaceMembershipChange(ctx, tx, actor, spaceID, memberID, previousRole.String, role); err != nil {
		return SpaceMember{}, err
	}
	return member, tx.Commit()
}

func (s *Store) RemoveSpaceMember(ctx context.Context, actor Principal, spaceID, memberID string) error {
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

func (s *Store) removeSpaceMember(ctx context.Context, actor Principal, spaceID, memberID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return err
	}
	var role string
	err = tx.QueryRowContext(ctx, `SELECT role FROM space_members WHERE tenant_id = $1 AND space_id = $2 AND member_id = $3`,
		actor.TenantID, spaceID, memberID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if err := removeMemberFromSpaceUserGroups(ctx, tx, actor, spaceID, memberID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE tenant_id = $1 AND space_id = $2 AND member_id = $3`,
		actor.TenantID, spaceID, memberID); err != nil {
		return err
	}
	if role == "admin" {
		if err := requireAnyEffectiveSpaceAdmin(ctx, tx, actor.TenantID, spaceID); err != nil {
			return err
		}
	}
	if err := appendSpaceMembershipChange(ctx, tx, actor, spaceID, memberID, role, ""); err != nil {
		return err
	}
	return tx.Commit()
}

func requireAnotherSpaceAdmin(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) error {
	return requireEffectiveSpaceAdmin(ctx, tx, tenantID, spaceID, memberID)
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
