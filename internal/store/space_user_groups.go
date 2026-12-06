package store

import (
	"context"
	"database/sql"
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
