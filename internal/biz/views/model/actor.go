// Package model defines view definitions and collaborator contracts.
package model

import "github.com/AsterLabsHQ/aster-server/internal/biz/authz"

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
