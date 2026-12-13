package identity

type UpdateTenantMemberProfileInput struct {
	Revision int64                `json:"revision"`
	Profile  *TenantMemberProfile `json:"profile"`
}

func (before TenantMemberProfile) ChangedFields(after TenantMemberProfile) []string {
	var changed []string
	for _, field := range []struct {
		name          string
		before, after *string
	}{
		{"name", before.Name, after.Name},
		{"employeeNo", before.EmployeeNo, after.EmployeeNo},
		{"jobTitle", before.JobTitle, after.JobTitle},
		{"employmentType", before.EmploymentType, after.EmploymentType},
		{"workEmail", before.WorkEmail, after.WorkEmail},
		{"workPhone", before.WorkPhone, after.WorkPhone},
	} {
		if (field.before == nil) != (field.after == nil) || field.before != nil && *field.before != *field.after {
			changed = append(changed, field.name)
		}
	}
	return changed
}
