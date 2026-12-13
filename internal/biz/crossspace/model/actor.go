// Package model contains the shared cross-space transaction contracts.
package model

import (
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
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

// Credentials reconstructs the typed subject and optional installation credential.
// The receiving operation still checks its live access and token scope.
func (actor Actor) Credentials() (authz.Subject, authz.InstallationBearer, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		if actor.IsApplication() {
			return authz.Subject{}, authz.InstallationBearer{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
		}
		return authz.Subject{}, authz.InstallationBearer{}, errs.Forbidden("tenant_membership_required", "需要组织成员权限")
	}
	if actor.TokenDigest == [32]byte{} {
		return subject, authz.InstallationBearer{}, nil
	}
	bearer, err := authz.NewInstallationBearer(subject, actor.TokenDigest)
	return subject, bearer, err
}
