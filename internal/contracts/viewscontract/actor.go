// Package viewskit defines the L2 zero-SQL contracts, shared DTOs, and
// transaction-bound collaborator seams for the views bounded context.
package viewscontract

import "ones.local/backend/internal/kernel/authz"

// Actor carries the verified identity and request correlation ID at the views
// service boundary.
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
