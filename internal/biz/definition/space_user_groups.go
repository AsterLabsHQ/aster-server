package definition

import identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"

type SpaceSystemUserGroup struct {
	ID            string                                    `json:"id"`
	Name          string                                    `json:"name"`
	MemberIDs     []string                                  `json:"memberIds"`
	DepartmentIDs []string                                  `json:"departmentIds,omitempty"`
	Departments   []identitymodel.PermissionGroupDepartment `json:"departments,omitempty"`
}

type SpaceUserGroupDirectory struct {
	SystemGroups            []SpaceSystemUserGroup                       `json:"systemGroups"`
	CustomGroups            []identitymodel.TenantPermissionGroupSummary `json:"customGroups"`
	DepartmentGrantRevision int64                                        `json:"departmentGrantRevision,omitempty"`
}
