package definition

// OrganizationDepartmentQuery finds departments by their exact name, or by a part
// of it in any case.
type OrganizationDepartmentQuery struct {
	Name    string
	Partial bool
}

type OrganizationDepartmentOption struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Name      string `json:"name"`
	ParentKey string `json:"parentKey,omitempty"`
}
