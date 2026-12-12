// Package planningkit defines the L2 zero-SQL contracts, shared DTOs, and
// transaction-bound collaborator seams for the planning bounded context.
package planningcontract

import "ones.local/backend/internal/kernel/authz"

// Actor carries the verified identity and request correlation ID at the
// planning service boundary.
type Actor struct {
	authz.Subject
	SystemTenantID string
	Bearer         authz.InstallationBearer
	RequestID      string
}

// IsSystem reports whether the actor represents an internal tenant-scoped
// system worker identity without a member or installation subject.
func (actor Actor) IsSystem() bool {
	return actor.Subject == (authz.Subject{}) && actor.SystemTenantID != ""
}

// TenantID returns the actor's tenant ID from its verified subject or system scope.
func (actor Actor) TenantID() string {
	if actor.IsSystem() {
		return actor.SystemTenantID
	}
	return actor.Subject.TenantID()
}

// IsApplication reports whether the actor represents an application
// installation or delegated installation identity rather than a member.
func (actor Actor) IsApplication() bool {
	return actor.Kind() == authz.Installation || actor.Kind() == authz.Delegated
}
