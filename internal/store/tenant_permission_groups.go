package store

import (
	"ones.local/backend/internal/identitycontract"
)

type TenantPermissionGroupSummary = identitycontract.TenantPermissionGroupSummary
type TenantPermissionGroup = identitycontract.TenantPermissionGroup
type CreateTenantPermissionGroupInput = identitycontract.CreateTenantPermissionGroupInput
type UpdateTenantPermissionGroupInput = identitycontract.UpdateTenantPermissionGroupInput

const permissionGroupColumns = `id, name, revision, active, COALESCE(space_id, '')`

func scanTenantPermissionGroup(row scanner) (TenantPermissionGroupSummary, error) {
	var group TenantPermissionGroupSummary
	err := row.Scan(&group.ID, &group.Name, &group.Revision, &group.Active, &group.SpaceID)
	return group, err
}
