package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/authz"
)

type SpaceSystemUserGroup struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
}

type SpaceUserGroupDirectory struct {
	SystemGroups            []SpaceSystemUserGroup         `json:"systemGroups"`
	CustomGroups            []TenantPermissionGroupSummary `json:"customGroups"`
	DepartmentGrantRevision int64                          `json:"departmentGrantRevision,omitempty"`
}

func (s *Store) SpaceUserGroups(ctx context.Context, actor Principal, spaceID string) (SpaceUserGroupDirectory, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceUserGroupDirectory{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceUserGroupDirectory{}, err
	}
	roster, err := queryRows(ctx, tx, func(row scanner) (SpaceMember, error) {
		var member SpaceMember
		err := row.Scan(&member.ID, &member.Role)
		return member, err
	}, `SELECT sm.member_id, sm.role FROM space_effective_members sm
		WHERE (sm.tenant_id, sm.space_id) = ($1, $2)
		ORDER BY sm.member_id COLLATE "C"`, actor.TenantID, spaceID)
	if err != nil {
		return SpaceUserGroupDirectory{}, err
	}
	departmentGrants, err := readSpaceDepartmentGrants(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceUserGroupDirectory{}, err
	}
	admins := SpaceSystemUserGroup{ID: "admin", Name: "空间管理员", MemberIDs: []string{}, DepartmentIDs: departmentGrants.AdminDepartmentIDs}
	members := SpaceSystemUserGroup{ID: "member", Name: "空间成员", MemberIDs: []string{}, DepartmentIDs: departmentGrants.MemberDepartmentIDs}
	for _, member := range roster {
		members.MemberIDs = append(members.MemberIDs, member.ID)
		if member.Role == "admin" {
			admins.MemberIDs = append(admins.MemberIDs, member.ID)
		}
	}
	groups, err := listPermissionGroups(ctx, tx, actor.TenantID, spaceID, false)
	if err != nil {
		return SpaceUserGroupDirectory{}, err
	}
	return SpaceUserGroupDirectory{SystemGroups: []SpaceSystemUserGroup{admins, members}, CustomGroups: sliceOrEmpty(groups),
		DepartmentGrantRevision: departmentGrants.Revision}, tx.Commit()
}

func (s *Store) SpaceUserGroup(ctx context.Context, actor Principal, spaceID, groupID string) (TenantPermissionGroup, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return TenantPermissionGroup{}, err
	}
	group, err := loadPermissionGroup(ctx, tx, actor.TenantID, spaceID, groupID, false)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, tx.Commit()
}

func (s *Store) CreateSpaceUserGroup(ctx context.Context, actor Principal, spaceID string, input CreateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	name, members, err := normalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	departments, err := normalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	defer tx.Rollback()
	scope, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	if s.spacePermissionGroupMutations == nil {
		return TenantPermissionGroup{}, errSpacePermissionGroupMutationsUnavailable
	}
	group, err := s.spacePermissionGroupMutations.CreateSpacePermissionGroup(ctx, scope, name, members, departments)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	if err := appendSpacePermissionGroupChange(ctx, tx, actor, nil, group); err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, tx.Commit()
}

func (s *Store) UpdateSpaceUserGroup(ctx context.Context, actor Principal, spaceID, groupID string, input UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error) {
	if input.Revision < 1 {
		return TenantPermissionGroup{}, invalid("invalid_revision", "请提供有效的权限组修订号")
	}
	name, members, err := normalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	departments, err := normalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	defer tx.Rollback()
	scope, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	group, err := loadPermissionGroup(ctx, tx, actor.TenantID, spaceID, groupID, true)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	if input.Revision != group.Revision {
		return TenantPermissionGroup{}, conflict("stale_permission_group_revision", "权限组已更新，请刷新后重试")
	}
	group, err = s.replaceSpacePermissionGroup(ctx, scope, actor, group, name, input.Active, members, departments)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	return group, tx.Commit()
}

func requireSpaceUserGroupWrite(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string) (authz.Context, error) {
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return authz.Context{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return authz.Context{}, err
	}
	return spacePermissionGroupScope(tx, actor, spaceID)
}

func spacePermissionGroupScope(tx *sql.Tx, actor Principal, spaceID string) (authz.Context, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return authz.Context{}, err
	}
	return authz.NewSpaceContext(tx, subject, actor.TenantID, spaceID, "space.manage")
}

var errSpacePermissionGroupMutationsUnavailable = errors.New("identity permission group mutations unavailable")

func (s *Store) replaceSpacePermissionGroup(ctx context.Context, scope authz.Context, actor Principal, before TenantPermissionGroup, name string, active bool, members, departments []string) (TenantPermissionGroup, error) {
	if s.spacePermissionGroupMutations == nil {
		return TenantPermissionGroup{}, errSpacePermissionGroupMutationsUnavailable
	}
	group, err := s.spacePermissionGroupMutations.ReplaceSpacePermissionGroup(ctx, scope, before, name, active, members, departments)
	if err != nil || group.Revision == before.Revision {
		return group, err
	}
	return group, appendSpacePermissionGroupChange(ctx, scope.Transaction(), actor, &before, group)
}

func appendSpacePermissionGroupChange(ctx context.Context, tx *sql.Tx, actor Principal, before *TenantPermissionGroup, group TenantPermissionGroup) error {
	eventType := "space.user_group_updated"
	if before == nil {
		eventType = "space.user_group_created"
	}
	return appendSpaceEvent(ctx, tx, actor, group.SpaceID, eventType,
		eventResource{Type: "space_user_group", ID: group.ID, Revision: group.Revision}, time.Now().UTC(),
		map[string]any{"groupId": group.ID, "revision": group.Revision},
		map[string]any{"before": before, "after": group})
}

var errSpaceUserGroupLocksBusy = errors.New("space user groups are locked")

func (s *Store) removeMemberFromSpaceUserGroups(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, memberID string) error {
	groups, err := lockSpaceUserGroups(ctx, tx, actor.TenantID, spaceID, memberID)
	if err != nil {
		return err
	}
	scope, err := spacePermissionGroupScope(tx, actor, spaceID)
	if err != nil {
		return err
	}
	for _, id := range groups {
		group, err := loadPermissionGroup(ctx, tx, actor.TenantID, spaceID, id, false)
		if err != nil {
			return err
		}
		if !slices.Contains(group.MemberIDs, memberID) {
			continue
		}
		members := slices.DeleteFunc(slices.Clone(group.MemberIDs), func(id string) bool { return id == memberID })
		if _, err := s.replaceSpacePermissionGroup(ctx, scope, actor, group, group.Name, group.Active, members, nil); err != nil {
			return err
		}
	}
	return nil
}

func lockSpaceUserGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID, memberID string) ([]string, error) {
	// Project writes may hold group locks in different orders. An unavailable lock
	// aborts this attempt so it releases the space lock and any group locks it took.
	groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT g.id FROM tenant_permission_groups g WHERE (g.tenant_id,g.space_id)=($1,$2)
		AND ($3='' OR EXISTS (SELECT 1 FROM tenant_permission_group_effective_members m
			WHERE (m.tenant_id,m.group_id,m.member_id)=(g.tenant_id,g.id,$3)))
		ORDER BY g.id FOR UPDATE OF g NOWAIT`, tenantID, spaceID, memberID)
	if err != nil {
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && pgError.Code == "55P03" {
			return nil, errSpaceUserGroupLocksBusy
		}
	}
	return groups, err
}

func appendSpaceMembershipChange(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, memberID, previousRole, role string) error {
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
		eventResource{Type: "space_member", ID: memberID}, time.Now().UTC(), data,
		map[string]any{"memberId": memberID, "action": action, "previousRole": previousRole, "role": role})
}
