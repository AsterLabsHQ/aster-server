package planning

import (
	"time"

	"github.com/google/uuid"
)

// PlanningTeamSummary summarizes one tenant planning team without roster origins.
type PlanningTeamSummary struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Visibility string    `json:"visibility"`
	Active     bool      `json:"active"`
	Revision   int64     `json:"revision"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// PlanningTeam holds a tenant planning team and its explicit member, department, and space origins.
type PlanningTeam struct {
	PlanningTeamSummary
	MemberIDs     []string `json:"memberIds"`
	DepartmentIDs []string `json:"departmentIds"`
	SpaceIDs      []string `json:"spaceIds"`
}

// CreatePlanningTeamInput creates a planning team.
type CreatePlanningTeamInput struct {
	Name          string   `json:"name"`
	Visibility    string   `json:"visibility"`
	MemberIDs     []string `json:"memberIds,omitempty"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
	SpaceIDs      []string `json:"spaceIds"`
}

// UpdatePlanningTeamInput updates a planning team at an expected revision.
type UpdatePlanningTeamInput struct {
	Name          string   `json:"name"`
	Visibility    string   `json:"visibility"`
	MemberIDs     []string `json:"memberIds,omitempty"`
	DepartmentIDs []string `json:"departmentIds,omitempty"`
	SpaceIDs      []string `json:"spaceIds"`
	Active        bool     `json:"active"`
	Revision      int64    `json:"revision"`
}

// ValidPlanningTeamID reports whether id is a canonical non-nil UUID string.
func ValidPlanningTeamID(id string) bool {
	value, err := uuid.Parse(id)
	return err == nil && value != uuid.Nil && value.String() == id
}
