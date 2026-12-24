package definition

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
)

// SpacePermissionGroupMutations applies Identity-owned writes in the transaction
// that already locked and authorized the space.
type SpacePermissionGroupMutations interface {
	CreateSpacePermissionGroup(ctx context.Context, scope authz.Context[sql.Tx], name string, members, departments []string) (identitymodel.TenantPermissionGroup, error)
	ReplaceSpacePermissionGroup(ctx context.Context, scope authz.Context[sql.Tx], before identitymodel.TenantPermissionGroup, name string, active bool, members, departments []string) (identitymodel.TenantPermissionGroup, error)
}

func WithSpacePermissionGroupMutations(mutations SpacePermissionGroupMutations) Option {
	return func(s *Service) { s.spacePermissionGroupMutations = mutations }
}

var errSpacePermissionGroupMutationsUnavailable = errors.New("identity permission group mutations unavailable")

func (s *Service) SpaceUserGroups(ctx context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceUserGroupDirectory, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceUserGroupDirectory, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return definitionbiz.SpaceUserGroupDirectory{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT sm.member_id, sm.role FROM space_effective_members sm
			WHERE (sm.tenant_id, sm.space_id) = ($1, $2)
			ORDER BY sm.member_id COLLATE "C"`, actor.TenantID(), spaceID)
		roster, err := querySpaceRows(rows, err, func(row scanner) (definitionbiz.SpaceMember, error) {
			var member definitionbiz.SpaceMember
			err := row.Scan(&member.ID, &member.Role)
			return member, err
		})
		if err != nil {
			return definitionbiz.SpaceUserGroupDirectory{}, err
		}
		departmentGrants, err := readSpaceDepartmentGrants(ctx, tx, actor.TenantID(), spaceID)
		if err != nil {
			return definitionbiz.SpaceUserGroupDirectory{}, err
		}
		admins := definitionbiz.SpaceSystemUserGroup{ID: "admin", Name: "空间管理员", MemberIDs: []string{}, DepartmentIDs: departmentGrants.AdminDepartmentIDs}
		members := definitionbiz.SpaceSystemUserGroup{ID: "member", Name: "空间成员", MemberIDs: []string{}, DepartmentIDs: departmentGrants.MemberDepartmentIDs}
		for _, member := range roster {
			members.MemberIDs = append(members.MemberIDs, member.ID)
			if member.Role == "admin" {
				admins.MemberIDs = append(admins.MemberIDs, member.ID)
			}
		}
		for _, group := range []*definitionbiz.SpaceSystemUserGroup{&admins, &members} {
			if group.Departments, err = permissionGroupDepartments(ctx, tx, actor.TenantID(), group.DepartmentIDs); err != nil {
				return definitionbiz.SpaceUserGroupDirectory{}, err
			}
		}
		groups, err := listPermissionGroups(ctx, tx, actor.TenantID(), spaceID, false)
		if err != nil {
			return definitionbiz.SpaceUserGroupDirectory{}, err
		}
		if err := countPermissionGroupMembers(ctx, tx, actor.TenantID(), spaceID, groups); err != nil {
			return definitionbiz.SpaceUserGroupDirectory{}, err
		}
		return definitionbiz.SpaceUserGroupDirectory{SystemGroups: []definitionbiz.SpaceSystemUserGroup{admins, members}, CustomGroups: groups,
			DepartmentGrantRevision: departmentGrants.Revision}, nil
	})
}

func (s *Service) SpaceUserGroup(ctx context.Context, actor definitionbiz.Actor, spaceID, groupID string) (identitymodel.TenantPermissionGroup, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (identitymodel.TenantPermissionGroup, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		group, err := loadSpacePermissionGroup(ctx, tx, actor.TenantID(), spaceID, groupID, false)
		if err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		return nameGroupDepartments(ctx, tx, actor.TenantID(), group)
	})
}

// The names stay out of the group that events and later writes use.
func nameGroupDepartments(ctx context.Context, tx *sql.Tx, tenantID string, group identitymodel.TenantPermissionGroup) (identitymodel.TenantPermissionGroup, error) {
	var err error
	group.Departments, err = permissionGroupDepartments(ctx, tx, tenantID, group.DepartmentIDs)
	return group, err
}

func permissionGroupDepartments(ctx context.Context, tx *sql.Tx, tenantID string, ids []string) ([]identitymodel.PermissionGroupDepartment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name FROM tenant_departments WHERE tenant_id=$1 AND id=ANY($2::text[])
		ORDER BY name COLLATE "C", id`, tenantID, ids)
	return querySpaceRows(rows, err, func(row scanner) (identitymodel.PermissionGroupDepartment, error) {
		var department identitymodel.PermissionGroupDepartment
		err := row.Scan(&department.ID, &department.Name)
		return department, err
	})
}

func countPermissionGroupMembers(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, groups []identitymodel.TenantPermissionGroupSummary) error {
	type groupCount struct {
		id    string
		count int
	}
	rows, err := tx.QueryContext(ctx, `SELECT g.id, count(m.member_id) FROM tenant_permission_groups g
		LEFT JOIN tenant_permission_group_effective_members m ON (m.tenant_id,m.group_id)=(g.tenant_id,g.id)
		WHERE (g.tenant_id,g.space_id)=($1,$2) GROUP BY g.id`, tenantID, spaceID)
	counts, err := querySpaceRows(rows, err, func(row scanner) (groupCount, error) {
		var item groupCount
		err := row.Scan(&item.id, &item.count)
		return item, err
	})
	if err != nil {
		return err
	}
	byID := make(map[string]int, len(counts))
	for _, item := range counts {
		byID[item.id] = item.count
	}
	for i := range groups {
		count := byID[groups[i].ID]
		groups[i].MemberCount = &count
	}
	return nil
}

func (s *Service) CreateSpaceUserGroup(ctx context.Context, actor definitionbiz.Actor, spaceID string, input identitymodel.CreateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	name, members, err := identitymodel.NormalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	departments, err := identitymodel.NormalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (identitymodel.TenantPermissionGroup, error) {
		scope, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID)
		if err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		if s.spacePermissionGroupMutations == nil {
			return identitymodel.TenantPermissionGroup{}, errSpacePermissionGroupMutationsUnavailable
		}
		group, err := s.spacePermissionGroupMutations.CreateSpacePermissionGroup(ctx, scope, name, members, departments)
		if err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		if err := s.appendSpacePermissionGroupChange(ctx, tx, actor, nil, group); err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		return nameGroupDepartments(ctx, tx, actor.TenantID(), group)
	})
}

func (s *Service) UpdateSpaceUserGroup(ctx context.Context, actor definitionbiz.Actor, spaceID, groupID string, input identitymodel.UpdateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	if input.Revision < 1 {
		return identitymodel.TenantPermissionGroup{}, invalid("invalid_revision", "请提供有效的权限组修订号")
	}
	name, members, err := identitymodel.NormalizePermissionGroupInput(input.Name, input.MemberIDs)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	departments, err := identitymodel.NormalizePermissionGroupDepartments(input.DepartmentIDs)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (identitymodel.TenantPermissionGroup, error) {
		scope, err := requireSpaceUserGroupWrite(ctx, tx, actor, spaceID)
		if err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		group, err := loadSpacePermissionGroup(ctx, tx, actor.TenantID(), spaceID, groupID, true)
		if err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		if input.Revision != group.Revision {
			return identitymodel.TenantPermissionGroup{}, conflict("stale_permission_group_revision", "权限组已更新，请刷新后重试")
		}
		group, err = s.replaceSpacePermissionGroup(ctx, scope, actor, group, name, input.Active, members, departments)
		if err != nil {
			return identitymodel.TenantPermissionGroup{}, err
		}
		return nameGroupDepartments(ctx, tx, actor.TenantID(), group)
	})
}

func requireSpaceUserGroupWrite(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID string) (authz.Context[sql.Tx], error) {
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return authz.Context[sql.Tx]{}, err
	}
	return spacePermissionGroupScope(tx, actor, spaceID)
}

func spacePermissionGroupScope(tx *sql.Tx, actor definitionbiz.Actor, spaceID string) (authz.Context[sql.Tx], error) {
	return authz.NewSpaceContext(tx, actor.Subject, actor.TenantID(), spaceID, "space.manage")
}

func (s *Service) replaceSpacePermissionGroup(ctx context.Context, scope authz.Context[sql.Tx], actor definitionbiz.Actor, before identitymodel.TenantPermissionGroup, name string, active bool, members, departments []string) (identitymodel.TenantPermissionGroup, error) {
	if s.spacePermissionGroupMutations == nil {
		return identitymodel.TenantPermissionGroup{}, errSpacePermissionGroupMutationsUnavailable
	}
	group, err := s.spacePermissionGroupMutations.ReplaceSpacePermissionGroup(ctx, scope, before, name, active, members, departments)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	if group.Revision == before.Revision {
		return group, nil
	}
	if err := s.appendSpacePermissionGroupChange(ctx, scope.Transaction(), actor, &before, group); err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	return group, nil
}

func (s *Service) appendSpacePermissionGroupChange(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, before *identitymodel.TenantPermissionGroup, group identitymodel.TenantPermissionGroup) error {
	eventType := "space.user_group_updated"
	if before == nil {
		eventType = "space.user_group_created"
	}
	return appendSpaceEvent(ctx, tx, actor, group.SpaceID, eventType,
		eventResource{Type: "space_user_group", ID: group.ID, Revision: group.Revision, Name: group.Name}, s.clock.Now().UTC(),
		map[string]any{"groupId": group.ID, "revision": group.Revision},
		map[string]any{"before": before, "after": group})
}

func (s *Service) removeMemberFromSpaceUserGroups(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, spaceID, memberID string) error {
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

func listPermissionGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, includeTenant bool) ([]identitymodel.TenantPermissionGroupSummary, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+permissionGroupColumns+`
		FROM tenant_permission_groups WHERE tenant_id = $1 AND (space_id = $2 OR ($3 AND space_id IS NULL))
		ORDER BY name, id`, tenantID, spaceID, includeTenant)
	return querySpaceRows(rows, err, scanPermissionGroup)
}

func scanPermissionGroup(row scanner) (identitymodel.TenantPermissionGroupSummary, error) {
	var group identitymodel.TenantPermissionGroupSummary
	err := row.Scan(&group.ID, &group.Name, &group.Revision, &group.Active, &group.SpaceID)
	return group, err
}

func scanPermissionGroupReference(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func loadSpacePermissionGroup(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string, write bool) (identitymodel.TenantPermissionGroup, error) {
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
		return identitymodel.TenantPermissionGroup{}, missing("permission_group_not_found", "权限组不存在或无法访问")
	}
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	memberRows, err := tx.QueryContext(ctx, `SELECT member_id FROM tenant_permission_group_members
		WHERE tenant_id = $1 AND group_id = $2`, tenantID, groupID)
	members, err := querySpaceRows(memberRows, err, scanPermissionGroupReference)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	slices.Sort(members)
	departmentRows, err := tx.QueryContext(ctx, `SELECT department_id FROM tenant_permission_group_departments WHERE (tenant_id, group_id) = ($1, $2)
		ORDER BY department_id COLLATE "C"`, tenantID, groupID)
	departments, err := querySpaceRows(departmentRows, err, scanPermissionGroupReference)
	if err != nil {
		return identitymodel.TenantPermissionGroup{}, err
	}
	return identitymodel.TenantPermissionGroup{TenantPermissionGroupSummary: summary, MemberIDs: members, DepartmentIDs: departments}, nil
}
