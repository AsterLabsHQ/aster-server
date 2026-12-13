package testworld

import "github.com/AsterLabsHQ/aster-server/internal/biz/authz"

// Actor describes identities used to seed or observe a test world. Production
// services still receive a canonical Subject and its installation proof.
type Actor struct {
	TenantID       string
	MemberID       string
	AppID          string
	InstallationID string
	RequestID      string
	tokenDigest    [32]byte
}

func (actor Actor) IsApplication() bool {
	return actor.AppID != "" || actor.InstallationID != "" || actor.tokenDigest != [32]byte{}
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

func (actor Actor) InstallationBearer() (authz.InstallationBearer, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return authz.InstallationBearer{}, err
	}
	return authz.NewInstallationBearer(subject, actor.tokenDigest)
}

func ObserveActor(subject authz.Subject, bearer authz.InstallationBearer, requestID string) Actor {
	return Actor{
		TenantID: subject.TenantID(), MemberID: subject.MemberID(),
		AppID: subject.ApplicationID(), InstallationID: subject.InstallationID(),
		RequestID: requestID, tokenDigest: bearer.TokenDigest(),
	}
}
