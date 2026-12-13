package route

import "github.com/AsterLabsHQ/aster-server/internal/biz/authz"

// HTTPEntry describes the authentication boundary before resource authorization.
// ApplicationScopes holds alternative sets of required scopes. A non-empty outer
// slice containing an empty set accepts an installation token without scope restrictions.
type HTTPEntry struct {
	Method            string
	Path              string
	Credentials       authz.CredentialSet
	ApplicationScopes [][]string
}

// AllowsSubject checks the credential class accepted at the route boundary.
// Application scopes and resource permissions are checked by the operation.
func (entry HTTPEntry) AllowsSubject(subject authz.Subject, credential authz.CredentialSet) bool {
	return subject.MatchesCredential(credential) && entry.Credentials.Allows(credential)
}
