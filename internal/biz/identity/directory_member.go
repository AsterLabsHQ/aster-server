package identity

import "time"

// TenantMemberProfile contains tenant-managed directory details for one member.
type TenantMemberProfile struct {
	Name           *string `json:"name"`
	EmployeeNo     *string `json:"employeeNo"`
	JobTitle       *string `json:"jobTitle"`
	EmploymentType *string `json:"employmentType"`
	WorkEmail      *string `json:"workEmail"`
	WorkPhone      *string `json:"workPhone"`
}

type TenantMember struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenantId"`
	Kind        string     `json:"kind"`
	Name        string     `json:"name"`
	Active      bool       `json:"active"`
	Status      string     `json:"status"`
	Revision    int64      `json:"revision"`
	TenantAdmin bool       `json:"tenantAdmin"`
	TenantRole  string     `json:"tenantRole"`
	CreatedAt   *time.Time `json:"createdAt"`
	UpdatedAt   *time.Time `json:"updatedAt"`
	JoinedAt    *time.Time `json:"joinedAt"`
	DisabledAt  *time.Time `json:"disabledAt"`
	LeftAt      *time.Time `json:"leftAt"`
	LastLoginAt *time.Time `json:"lastLoginAt"`
	// Login is the local sign-in name; LoginActivated reports whether its password has been set.
	Login          *string              `json:"login"`
	LoginActivated bool                 `json:"loginActivated"`
	Profile        *TenantMemberProfile `json:"profile,omitempty"`
}
