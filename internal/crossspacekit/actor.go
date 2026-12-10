// Package crossspacekit contains the shared cross-space transaction contracts.
package crossspacekit

import (
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/validate"
)

var identifier = validate.ConfigIdentifierPattern

// ValidIdentifier reports whether a configuration identifier is well formed.
func ValidIdentifier(value string) bool {
	return identifier.MatchString(value)
}

// Actor carries the originating principal and credential proof across transaction collaborators.
type Actor struct {
	TenantID       string
	MemberID       string
	RequestID      string
	AppID          string
	InstallationID string
	TokenDigest    [32]byte
}

func (actor Actor) IsApplication() bool {
	return actor.AppID != "" || actor.InstallationID != "" || actor.TokenDigest != [32]byte{}
}

func (actor Actor) AuthorizationSubject() (authz.Subject, error) {
	if !actor.IsApplication() {
		return authz.NewMemberSubject(actor.TenantID, actor.MemberID)
	}
	if actor.MemberID != "" {
		return authz.Subject{}, authz.ErrInvalidSubject
	}
	return authz.NewInstallationSubject(actor.TenantID, actor.AppID, actor.InstallationID)
}
