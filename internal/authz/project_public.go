package authz

import (
	"errors"
	"slices"
)

var ErrInvalidProjectPublicAudience = errors.New("invalid project public audience")

// ProjectPublicAudience bounds a project-public output projection to projects
// in one tenant. The projection still evaluates the applicable public policy.
type ProjectPublicAudience struct {
	tenantID   string
	projectIDs []string
}

func NewProjectPublicAudience(tenantID string, projectIDs []string) (ProjectPublicAudience, error) {
	if !validScopeID(tenantID) || len(projectIDs) == 0 {
		return ProjectPublicAudience{}, ErrInvalidProjectPublicAudience
	}
	for _, projectID := range projectIDs {
		if !validScopeID(projectID) {
			return ProjectPublicAudience{}, ErrInvalidProjectPublicAudience
		}
	}
	canonical := slices.Clone(projectIDs)
	slices.Sort(canonical)
	return ProjectPublicAudience{tenantID: tenantID, projectIDs: slices.Compact(canonical)}, nil
}

func (audience ProjectPublicAudience) Allows(tenantID, projectID string) bool {
	if audience.tenantID != tenantID {
		return false
	}
	_, found := slices.BinarySearch(audience.projectIDs, projectID)
	return found
}
