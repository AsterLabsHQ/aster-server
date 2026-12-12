package definition

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/contracts/identitycontract"
	"ones.local/backend/internal/kernel/authz"
)

type SpaceSystemUserGroup struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
}

type SpaceUserGroupDirectory struct {
	SystemGroups            []SpaceSystemUserGroup                          `json:"systemGroups"`
	CustomGroups            []identitycontract.TenantPermissionGroupSummary `json:"customGroups"`
	DepartmentGrantRevision int64                                           `json:"departmentGrantRevision,omitempty"`
}

// SpacePermissionGroupMutations applies Identity-owned writes in the transaction
// that already locked and authorized the space.
type SpacePermissionGroupMutations interface {
	CreateSpacePermissionGroup(ctx context.Context, scope authz.Context, name string, members, departments []string) (identitycontract.TenantPermissionGroup, error)
	ReplaceSpacePermissionGroup(ctx context.Context, scope authz.Context, before identitycontract.TenantPermissionGroup, name string, active bool, members, departments []string) (identitycontract.TenantPermissionGroup, error)
}

func WithSpacePermissionGroupMutations(mutations SpacePermissionGroupMutations) Option {
	return func(s *Service) { s.spacePermissionGroupMutations = mutations }
}

var errSpacePermissionGroupMutationsUnavailable = errors.New("identity permission group mutations unavailable")

func (s *Service) SpaceUserGroups(ctx context.Context, actor Actor, spaceID string) (SpaceUserGroupDirectory, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (SpaceUserGroupDirectory, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return SpaceUserGroupDirectory{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT sm.member_id, sm.role FROM space_effective_members sm
			WHERE (sm.tenant_id, sm.space_id) = ($1, $2)
			ORDER BY sm.member_id COLLATE "C"`, actor.TenantID(), spaceID)
		roster, err := querySpaceRows(rows, err, func(row scanner) (SpaceMember, error) {
			var member SpaceMember
			err := row.Scan(&member.ID, &member.Role)
			return member, err
		})
		if err != nil {
			return SpaceUserGroupDirectory{}, err
		}
		departmentGrants, err := readSpaceDepartmentGrants(ctx, tx, actor.TenantID(), spaceID)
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
		groups, err := listPermissionGroups(ctx, tx, actor.TenantID(), spaceID, false)
		if err != nil {
			return SpaceUserGroupDirectory{}, err
		}
		return SpaceUserGroupDirectory{SystemGroups: []SpaceSystemUserGroup{admins, members}, CustomGroups: groups,
			DepartmentGrantRevision: departmentGrants.Revision}, nil
	})
}

func (s *Service) SpaceUserGroup(ctx context.Context, actor Actor, spaceID, groupID string) (identitycontract.TenantPermissionGroup, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (identitycontract.TenantPermissionGroup, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return identitycontract.TenantPermissionGroup{}, err
		}
		return loadSpacePermissionGroup(ctx, tx, actor.TenantID(), spaceID, groupID, false)
	})
}

func (s *Service) CreateSpaceUserGroup(ctx context.Context, actor Actor, spaceID string, input identitycontract.CreateTenantPermissionGroupInput) (identitycontract.TenantPermissionGroup, error) {
	name, members, err := identitycontract.NormalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	departments, err := identitycontract.NormalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (identitycontract.TenantPermissionGroup, error) {
		scope, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID)
		if err != nil {
			return identitycontract.TenantPermissionGroup{}, err
		}
		if s.spacePermissionGroupMutations == nil {
			return identitycontract.TenantPermissionGroup{}, errSpacePermissionGroupMutationsUnavailable
		}
		group, err := s.spacePermissionGroupMutations.CreateSpacePermissionGroup(ctx, scope, name, members, departments)
		if err != nil {
			return identitycontract.TenantPermissionGroup{}, err
		}
		if err := s.appendSpacePermissionGroupChange(ctx, tx, actor, nil, group); err != nil {
			return identitycontract.TenantPermissionGroup{}, err
		}
		return group, nil
	})
}

func (s *Service) UpdateSpaceUserGroup(ctx context.Context, actor Actor, spaceID, groupID string, input identitycontract.UpdateTenantPermissionGroupInput) (identitycontract.TenantPermissionGroup, error) {
	if input.Revision < 1 {
		return identitycontract.TenantPermissionGroup{}, invalid("invalid_revision", "请提供有效的权限组修订号")
	}
	name, members, err := identitycontract.NormalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	departments, err := identitycontract.NormalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (identitycontract.TenantPermissionGroup, error) {
		scope, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID)
		if err != nil {
			return identitycontract.TenantPermissionGroup{}, err
		}
		group, err := loadSpacePermissionGroup(ctx, tx, actor.TenantID(), spaceID, groupID, true)
		if err != nil {
			return identitycontract.TenantPermissionGroup{}, err
		}
		if input.Revision != group.Revision {
			return identitycontract.TenantPermissionGroup{}, conflict("stale_permission_group_revision", "权限组已更新，请刷新后重试")
		}
		return s.replaceSpacePermissionGroup(ctx, scope, actor, group, name, input.Active, members, departments)
	})
}

func requireSpaceUserGroupWrite(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string) (authz.Context, error) {
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return authz.Context{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return authz.Context{}, err
	}
	return spacePermissionGroupScope(tx, actor, spaceID)
}

func spacePermissionGroupScope(tx *sql.Tx, actor Actor, spaceID string) (authz.Context, error) {
	return authz.NewSpaceContext(tx, actor.Subject, actor.TenantID(), spaceID, "space.manage")
}

func (s *Service) replaceSpacePermissionGroup(ctx context.Context, scope authz.Context, actor Actor, before identitycontract.TenantPermissionGroup, name string, active bool, members, departments []string) (identitycontract.TenantPermissionGroup, error) {
	if s.spacePermissionGroupMutations == nil {
		return identitycontract.TenantPermissionGroup{}, errSpacePermissionGroupMutationsUnavailable
	}
	group, err := s.spacePermissionGroupMutations.ReplaceSpacePermissionGroup(ctx, scope, before, name, active, members, departments)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	if group.Revision == before.Revision {
		return group, nil
	}
	if err := s.appendSpacePermissionGroupChange(ctx, scope.Transaction(), actor, &before, group); err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	return group, nil
}

func (s *Service) appendSpacePermissionGroupChange(ctx context.Context, tx *sql.Tx, actor Actor, before *identitycontract.TenantPermissionGroup, group identitycontract.TenantPermissionGroup) error {
	eventType := "space.user_group_updated"
	if before == nil {
		eventType = "space.user_group_created"
	}
	return appendSpaceEvent(ctx, tx, actor, group.SpaceID, eventType,
		eventResource{Type: "space_user_group", ID: group.ID, Revision: group.Revision}, s.clock.Now().UTC(),
		map[string]any{"groupId": group.ID, "revision": group.Revision},
		map[string]any{"before": before, "after": group})
}

func (s *Service) removeMemberFromSpaceUserGroups(ctx context.Context, tx *sql.Tx, actor Actor, spaceID, memberID string) error {
	groups, err := lockSpaceUserGroups(ctx, tx, actor.TenantID(), spaceID, memberID)
	if err != nil {
		return err
	}
	scope, err := spacePermissionGroupScope(tx, actor, spaceID)
	if err != nil {
		return err
	}
	for _, id := range groups {
		group, err := loadSpacePermissionGroup(ctx, tx, actor.TenantID(), spaceID, id, false)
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
	rows, err := tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g WHERE (g.tenant_id,g.space_id)=($1,$2)
		AND ($3='' OR EXISTS (SELECT 1 FROM tenant_permission_group_effective_members m
			WHERE (m.tenant_id,m.group_id,m.member_id)=(g.tenant_id,g.id,$3)))
		ORDER BY g.id FOR UPDATE OF g NOWAIT`, tenantID, spaceID, memberID)
	groups, err := querySpaceRows(rows, err, scanPermissionGroupReference)
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == "55P03" {
		return nil, errSpaceUserGroupLocksBusy
	}
	return groups, err
}

const permissionGroupColumns = `id, name, revision, active, COALESCE(space_id, '')`

func listPermissionGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, includeTenant bool) ([]identitycontract.TenantPermissionGroupSummary, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+permissionGroupColumns+`
		FROM tenant_permission_groups WHERE tenant_id = $1 AND (space_id = $2 OR ($3 AND space_id IS NULL))
		ORDER BY name, id`, tenantID, spaceID, includeTenant)
	return querySpaceRows(rows, err, scanPermissionGroup)
}

func scanPermissionGroup(row scanner) (identitycontract.TenantPermissionGroupSummary, error) {
	var group identitycontract.TenantPermissionGroupSummary
	err := row.Scan(&group.ID, &group.Name, &group.Revision, &group.Active, &group.SpaceID)
	return group, err
}

func scanPermissionGroupReference(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func loadSpacePermissionGroup(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string, write bool) (identitycontract.TenantPermissionGroup, error) {
	const query = `SELECT ` + permissionGroupColumns + ` FROM tenant_permission_groups WHERE tenant_id = $1 AND id = $2
		AND space_id IS NOT DISTINCT FROM NULLIF($3::text, '')`
	var row *sql.Row
	if write {
		row = tx.QueryRowContext(ctx, query+" FOR UPDATE", tenantID, groupID, spaceID)
	} else {
		row = tx.QueryRowContext(ctx, query, tenantID, groupID, spaceID)
	}
	summary, err := scanPermissionGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return identitycontract.TenantPermissionGroup{}, missing("permission_group_not_found", "权限组不存在或无法访问")
	}
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	memberRows, err := tx.QueryContext(ctx, `SELECT member_id FROM tenant_permission_group_members
		WHERE tenant_id = $1 AND group_id = $2`, tenantID, groupID)
	members, err := querySpaceRows(memberRows, err, scanPermissionGroupReference)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	slices.Sort(members)
	departmentRows, err := tx.QueryContext(ctx, `SELECT department_id FROM tenant_permission_group_departments WHERE (tenant_id, group_id) = ($1, $2)
		ORDER BY department_id COLLATE "C"`, tenantID, groupID)
	departments, err := querySpaceRows(departmentRows, err, scanPermissionGroupReference)
	if err != nil {
		return identitycontract.TenantPermissionGroup{}, err
	}
	return identitycontract.TenantPermissionGroup{TenantPermissionGroupSummary: summary, MemberIDs: members, DepartmentIDs: departments}, nil
}
