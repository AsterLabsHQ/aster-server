package definition

import definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"

type Space = definitionmodel.Space

// SpaceMember is a member with the higher one of their own role and the roles
// of their departments. Only space administrators see where the role is from.
type SpaceMember struct {
	ID          string                  `json:"id"`
	Name        string                  `json:"name"`
	Role        string                  `json:"role"`
	Kind        string                  `json:"kind"`
	Disabled    bool                    `json:"disabled"`
	DirectRole  string                  `json:"directRole,omitempty"`
	Departments []SpaceMemberDepartment `json:"departments,omitempty"`
}

// SpaceMemberDepartment is a department grant that a member belongs to, also
// through a department below it.
type SpaceMemberDepartment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type Member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
}
