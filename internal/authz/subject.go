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
	runtimeID           string
	projectID           string
	runID               string
	attempt             int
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

// NewRuntimeSubject identifies a daemon independently of any member or run.
func NewRuntimeSubject(tenantID, runtimeID string) (Subject, error) {
	if !validScopeID(tenantID) || !validScopeID(runtimeID) {
		return Subject{}, ErrInvalidSubject
	}
	return Subject{kind: Runtime, tenantID: tenantID, runtimeID: runtimeID}, nil
}

// NewAgentDelegatedSubject binds an executing agent and a represented human
// to one run attempt. The caller verifies both live membership kinds and grants.
func NewAgentDelegatedSubject(agent, representedMember Subject, projectID, runID string, attempt int) (Subject, error) {
	if agent.kind != Member || representedMember.kind != Member ||
		agent.tenantID != representedMember.tenantID || agent.memberID == representedMember.memberID ||
		!validScopeID(projectID) || !validScopeID(runID) || attempt < 1 {
		return Subject{}, ErrInvalidSubject
	}
	return Subject{
		kind: AgentDelegated, tenantID: agent.tenantID,
		memberID: agent.memberID, representedMemberID: representedMember.memberID,
		projectID: projectID, runID: runID, attempt: attempt,
	}, nil
}

func (subject Subject) Kind() SubjectKinds { return subject.kind }
func (subject Subject) TenantID() string   { return subject.tenantID }

// MemberID identifies an executing member; a delegated installation executes as itself.
func (subject Subject) MemberID() string            { return subject.memberID }
func (subject Subject) ApplicationID() string       { return subject.applicationID }
func (subject Subject) InstallationID() string      { return subject.installationID }
func (subject Subject) RepresentedMemberID() string { return subject.representedMemberID }
func (subject Subject) RuntimeID() string           { return subject.runtimeID }
func (subject Subject) ProjectID() string           { return subject.projectID }
func (subject Subject) RunID() string               { return subject.runID }
func (subject Subject) Attempt() int                { return subject.attempt }

// MatchesCredential checks identity shape against one already authenticated credential.
func (subject Subject) MatchesCredential(credential CredentialSet) bool {
	switch credential {
	case CredentialMemberSession, CredentialMemberToken:
		return subject.kind == Member
	case CredentialInstallationToken:
		return subject.kind == Installation
	case CredentialAgentRuntime:
		return subject.kind == Runtime
	case CredentialAgentRun:
		return subject.kind == AgentDelegated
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
