// Package workitemkit defines the L2 zero-SQL contracts, shared DTOs,
// validation helpers, and transaction-bound collaborator seams for the
// workitem bounded context.
package workitemcontract

import "ones.local/backend/internal/kernel/authz"

// Actor carries the verified identity and request correlation ID at the
// workitem service boundary.
type Actor struct {
	authz.Subject
	Bearer    authz.InstallationBearer
	RequestID string
	// SystemTenantID carries the tenant ID for internal system actors (such as
	// cross-space sync jobs) that have no member or application subject.
	SystemTenantID string
}

// TenantID returns the subject tenant ID, falling back to SystemTenantID for
// internal system actors.
func (actor Actor) TenantID() string {
	if id := actor.Subject.TenantID(); id != "" {
		return id
	}
	return actor.SystemTenantID
}

// IsSystem reports whether the actor represents an internal tenant-scoped
// system command without a member or application subject.
func (actor Actor) IsSystem() bool {
	return actor.Subject == (authz.Subject{}) && actor.SystemTenantID != ""
}

// IsApplication reports whether the actor represents an application
// installation or delegated installation identity rather than a member.
func (actor Actor) IsApplication() bool {
	return actor.Kind() == authz.Installation || actor.Kind() == authz.Delegated
}
