package authz

import "testing"

func TestMemberTokenEntryClass(t *testing.T) {
	for _, tc := range []struct {
		credentials CredentialSet
		want        string
	}{
		{CredentialMemberToken, "member-token-only"},
		{MemberCredentials, "member-only"},
		{CredentialMemberSession, "session-only"},
		{CredentialInstallationSecret, "credential-exchange"},
	} {
		if got := tc.credentials.Class(); got != tc.want {
			t.Errorf("class for %v = %q, want %q", tc.credentials.Names(), got, tc.want)
		}
	}
}
