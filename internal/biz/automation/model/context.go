package model

import "github.com/AsterLabsHQ/aster-server/internal/biz/authz"

// Actor carries the identity and credential coordinates already supplied by a composition root.
type Actor struct {
	TenantID       string
	MemberID       string
	RequestID      string
	AppID          string
	InstallationID string
	TokenDigest    [32]byte `json:"-"`
}

func (a Actor) IsApplication() bool {
	return a.AppID != "" || a.InstallationID != "" || a.TokenDigest != [32]byte{}
}

func (a Actor) AuthorizationSubject() (authz.Subject, error) {
	if !a.IsApplication() {
		return authz.NewMemberSubject(a.TenantID, a.MemberID)
	}
	if a.MemberID != "" {
		return authz.Subject{}, authz.ErrInvalidSubject
	}
	return authz.NewInstallationSubject(a.TenantID, a.AppID, a.InstallationID)
}

// Cause identifies the initiating rule run for audit attribution.
type Cause struct {
	ProjectID string
	RunID     string
}

func MergeCause(a, b Cause) Cause {
	if b.RunID == "" {
		return a
	}
	if a.RunID == "" || b.ProjectID < a.ProjectID || (b.ProjectID == a.ProjectID && b.RunID < a.RunID) {
		return b
	}
	return a
}
