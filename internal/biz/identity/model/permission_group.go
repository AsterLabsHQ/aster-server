// Package model contains the permission group records shared with
// space and project callers during the identity extraction.
package model

type TenantPermissionGroupSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	Active   bool   `json:"active"`
	SpaceID  string `json:"spaceId,omitempty"`
	// MemberCount includes the members of bound departments. Only the user group directory of a space sets it.
	MemberCount *int `json:"memberCount,omitempty"`
}

type PermissionGroupDepartment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type TenantPermissionGroup struct {
	TenantPermissionGroupSummary
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
	// Only answers to space administrators have the names.
	Departments []PermissionGroupDepartment `json:"departments,omitempty"`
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
