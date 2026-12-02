package authz

import (
	"errors"
	"strings"
)

var ErrInvalidSubject = errors.New("invalid authorization subject")

// Subject carries the identity coordinates established by the caller's execution
// boundary. Constructing it does not authenticate credentials or authorize an operation.
type Subject struct {
	kind                SubjectKinds
	tenantID            string
	memberID            string
	applicationID       string
	installationID      string
	representedMemberID string
}

func NewMemberSubject(tenantID, memberID string) (Subject, error) {
	if !validScopeID(tenantID) || !validScopeID(memberID) {
		return Subject{}, ErrInvalidSubject
	}
	return Subject{kind: Member, tenantID: tenantID, memberID: memberID}, nil
}

func NewInstallationSubject(tenantID, applicationID, installationID string) (Subject, error) {
	if !validScopeID(tenantID) || !validScopeID(applicationID) || !validScopeID(installationID) {
		return Subject{}, ErrInvalidSubject
	}
	return Subject{
		kind: Installation, tenantID: tenantID,
		applicationID: applicationID, installationID: installationID,
	}, nil
}

func NewDelegatedSubject(installation, representedMember Subject) (Subject, error) {
	if installation.kind != Installation || representedMember.kind != Member ||
		installation.tenantID != representedMember.tenantID {
		return Subject{}, ErrInvalidSubject
	}
	return Subject{
		kind: Delegated, tenantID: installation.tenantID,
		applicationID: installation.applicationID, installationID: installation.installationID,
		representedMemberID: representedMember.memberID,
	}, nil
}

func (subject Subject) Kind() SubjectKinds { return subject.kind }
func (subject Subject) TenantID() string   { return subject.tenantID }

// MemberID identifies an executing member; a delegated installation executes as itself.
func (subject Subject) MemberID() string            { return subject.memberID }
func (subject Subject) ApplicationID() string       { return subject.applicationID }
func (subject Subject) InstallationID() string      { return subject.installationID }
func (subject Subject) RepresentedMemberID() string { return subject.representedMemberID }

// MatchesCredential checks identity shape against one already authenticated credential.
func (subject Subject) MatchesCredential(credential CredentialSet) bool {
	switch credential {
	case CredentialMemberSession, CredentialMemberToken:
		return subject.kind == Member
	case CredentialInstallationToken:
		return subject.kind == Installation
	default:
		return false
	}
}

// AllowsSubject checks the credential class accepted at the route boundary.
// Application scopes and resource permissions are checked by the operation.
func (entry HTTPEntry) AllowsSubject(subject Subject, credential CredentialSet) bool {
	return subject.MatchesCredential(credential) && entry.Credentials.Allows(credential)
}

func validScopeID(value string) bool {
	return value != "" && strings.TrimSpace(value) == value
}
