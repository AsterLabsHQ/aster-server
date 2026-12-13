package definition

type SpaceDepartmentGrants struct {
	Revision            int64    `json:"revision"`
	AdminDepartmentIDs  []string `json:"adminDepartmentIds"`
	MemberDepartmentIDs []string `json:"memberDepartmentIds"`
}

type SpaceDepartmentGrantsInput SpaceDepartmentGrants
