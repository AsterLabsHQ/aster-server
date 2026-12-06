package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/identitycontract"
)

type TenantPermissionGroupSummary = identitycontract.TenantPermissionGroupSummary
type TenantPermissionGroup = identitycontract.TenantPermissionGroup
type CreateTenantPermissionGroupInput = identitycontract.CreateTenantPermissionGroupInput
type UpdateTenantPermissionGroupInput = identitycontract.UpdateTenantPermissionGroupInput

func (s *Store) SpacePermissionGroups(ctx context.Context, actor Principal, spaceID string) ([]TenantPermissionGroupSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	groups, err := listPermissionGroups(ctx, tx, actor.TenantID, spaceID, true)
	if err != nil {
		return nil, err
	}
	return groups, tx.Commit()
}

func (s *Store) ProjectPermissionGroups(ctx context.Context, actor Principal, projectID string) ([]TenantPermissionGroupSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, projectID).Scan(&spaceID); err != nil {
		return nil, err
	}
	groups, err := listPermissionGroups(ctx, tx, actor.TenantID, spaceID, true)
	if err != nil {
		return nil, err
	}
	return groups, tx.Commit()
}

const permissionGroupColumns = `id, name, revision, active, COALESCE(space_id, '')`

func listPermissionGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, includeTenant bool) ([]TenantPermissionGroupSummary, error) {
	return queryRows(ctx, tx, scanTenantPermissionGroup, `SELECT `+permissionGroupColumns+`
		FROM tenant_permission_groups WHERE tenant_id = $1 AND (space_id = $2 OR ($3 AND space_id IS NULL))
		ORDER BY name, id`, tenantID, spaceID, includeTenant)
}

func scanTenantPermissionGroup(row scanner) (TenantPermissionGroupSummary, error) {
	var group TenantPermissionGroupSummary
	err := row.Scan(&group.ID, &group.Name, &group.Revision, &group.Active, &group.SpaceID)
	return group, err
}

func loadPermissionGroup(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string, write bool) (TenantPermissionGroup, error) {
	query := `SELECT ` + permissionGroupColumns + ` FROM tenant_permission_groups WHERE tenant_id = $1 AND id = $2
		AND space_id IS NOT DISTINCT FROM NULLIF($3::text, '')`
	if write {
		query += " FOR UPDATE"
	}
	summary, err := scanTenantPermissionGroup(tx.QueryRowContext(ctx, query, tenantID, groupID, spaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return TenantPermissionGroup{}, missing("permission_group_not_found", "权限组不存在或无法访问")
	}
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	members, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT member_id FROM tenant_permission_group_members WHERE tenant_id = $1 AND group_id = $2`, tenantID, groupID)
	if err != nil {
		return TenantPermissionGroup{}, err
	}
	slices.Sort(members)
	departments, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT department_id FROM tenant_permission_group_departments WHERE (tenant_id, group_id) = ($1, $2)
		ORDER BY department_id COLLATE "C"`, tenantID, groupID)
	return TenantPermissionGroup{TenantPermissionGroupSummary: summary, MemberIDs: members, DepartmentIDs: departments}, err
}

func permissionGroupDifference(all, other []string) []string {
	var difference []string
	for _, id := range all {
		if _, exists := slices.BinarySearch(other, id); !exists {
			difference = append(difference, id)
		}
	}
	return difference
}
