package identity

type OrganizationDirectory struct {
	Revision       int64                       `json:"revision"`
	Departments    []OrganizationDepartment    `json:"departments"`
	ReportingLines []OrganizationReportingLine `json:"reportingLines"`
}

type OrganizationDirectoryInput struct {
	Revision       int64                         `json:"revision"`
	Departments    []OrganizationDepartmentInput `json:"departments"`
	ReportingLines *[]OrganizationReportingLine  `json:"reportingLines,omitempty"`
}

type OrganizationDepartment struct {
	ID        string   `json:"id"`
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	ParentKey string   `json:"parentKey,omitempty"`
	Active    bool     `json:"active"`
	MemberIDs []string `json:"memberIds"`
}

type OrganizationDepartmentInput struct {
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	ParentKey string   `json:"parentKey,omitempty"`
	Active    bool     `json:"active"`
	MemberIDs []string `json:"memberIds"`
}
