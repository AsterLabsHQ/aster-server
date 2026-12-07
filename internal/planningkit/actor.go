// Package planningkit defines the L2 zero-SQL contracts, shared DTOs, and
// transaction-bound collaborator seams for the planning bounded context.
package planningkit

import "ones.local/backend/internal/authz"

// Actor carries the verified identity and request correlation ID at the
// planning service boundary.
type Actor struct {
	authz.Subject
	Bearer    authz.InstallationBearer
	RequestID string
}

// IsApplication reports whether the actor represents an application
// installation or delegated installation identity rather than a member.
func (actor Actor) IsApplication() bool {
	return actor.Kind() == authz.Installation || actor.Kind() == authz.Delegated
}
