package authz

// CredentialSet holds the distinct credentials accepted at an HTTP entry.
// Each set bit is an alternative, not an additional required credential.
type CredentialSet uint16

const (
	CredentialAnonymous CredentialSet = 1 << iota
	CredentialMemberSession
	CredentialMemberToken
	CredentialInstallationToken
	CredentialInstallationSecret
	CredentialSignInTicket
	CredentialAccountSession
	CredentialPassword
	CredentialPasswordSetupToken
	CredentialAgentRuntime
	CredentialAgentRun
)

const (
	MemberCredentials               = CredentialMemberSession | CredentialMemberToken
	MemberOrInstallationCredentials = MemberCredentials | CredentialInstallationToken
)

// HTTPEntry describes the authentication boundary before resource authorization.
// ApplicationScopes holds alternative sets of required scopes. A non-empty outer
// slice containing an empty set accepts an installation token without scope restrictions.
type HTTPEntry struct {
	Method            string
	Path              string
	Credentials       CredentialSet
	ApplicationScopes [][]string
}

func (set CredentialSet) Allows(credential CredentialSet) bool {
	return credential != 0 && set&credential == credential
}

func (set CredentialSet) Class() string {
	switch set {
	case CredentialAnonymous:
		return "public"
	case CredentialMemberSession:
		return "session-only"
	case CredentialAnonymous | CredentialMemberSession:
		return "session-optional"
	case CredentialAccountSession:
		return "account-session"
	case MemberCredentials:
		return "member-only"
	case CredentialInstallationToken, MemberOrInstallationCredentials:
		return "installation"
	case CredentialAgentRuntime:
		return "agent-runtime"
	case CredentialAgentRun:
		return "agent-run"
	default:
		return "credential-exchange"
	}
}

func (set CredentialSet) Names() []string {
	var names []string
	for _, entry := range []struct {
		credential CredentialSet
		name       string
	}{
		{CredentialAnonymous, "anonymous"},
		{CredentialMemberSession, "member-session"},
		{CredentialMemberToken, "member-token"},
		{CredentialInstallationToken, "installation-token"},
		{CredentialInstallationSecret, "installation-secret"},
		{CredentialSignInTicket, "sign-in-ticket"},
		{CredentialAccountSession, "account-session"},
		{CredentialPassword, "password"},
		{CredentialPasswordSetupToken, "password-setup-token"},
		{CredentialAgentRuntime, "agent-runtime"},
		{CredentialAgentRun, "agent-run"},
	} {
		if set.Allows(entry.credential) {
			names = append(names, entry.name)
		}
	}
	return names
}
