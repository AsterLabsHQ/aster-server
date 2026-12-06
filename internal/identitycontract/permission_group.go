// Package identitycontract contains the permission group records shared with
// space and project callers during the identity extraction.
package identitycontract

type TenantPermissionGroupSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	Active   bool   `json:"active"`
	SpaceID  string `json:"spaceId,omitempty"`
}

type TenantPermissionGroup struct {
	TenantPermissionGroupSummary
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
}

type CreateTenantPermissionGroupInput struct {
	Name          string    `json:"name"`
	MemberIDs     []string  `json:"memberIds"`
	DepartmentIDs *[]string `json:"departmentIds,omitempty"`
}

type UpdateTenantPermissionGroupInput struct {
	Name          string    `json:"name"`
	Revision      int64     `json:"revision"`
	Active        bool      `json:"active"`
	MemberIDs     []string  `json:"memberIds"`
	DepartmentIDs *[]string `json:"departmentIds,omitempty"`
}
