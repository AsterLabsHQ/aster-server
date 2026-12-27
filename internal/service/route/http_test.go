package route

import (
	"errors"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

func TestAgentCredentialsRequireExactSubjectAndEntry(t *testing.T) {
	agent, _ := authz.NewMemberSubject("tenant", "agent")
	human, _ := authz.NewMemberSubject("tenant", "human")
	runtime, _ := authz.NewRuntimeSubject("tenant", "runtime")
	run, _ := authz.NewAgentDelegatedSubject(agent, human, "project", "run", 1)
	install, _ := authz.NewInstallationSubject("tenant", "app", "install")
	delegated, _ := authz.NewDelegatedSubject(install, human)
	for _, tc := range []struct {
		subject    authz.Subject
		credential authz.CredentialSet
		kind, name string
	}{
		{runtime, authz.CredentialAgentRuntime, "runtime", "agent-runtime"},
		{run, authz.CredentialAgentRun, "agent-delegated", "agent-run"},
	} {
		if !slices.Equal(tc.subject.Kind().Names(), []string{tc.kind}) ||
			!slices.Equal(tc.credential.Names(), []string{tc.name}) || tc.credential.Class() != tc.name {
			t.Errorf("unexpected names or class for %s", tc.name)
		}
		entry := HTTPEntry{Credentials: tc.credential}
		if !entry.AllowsSubject(tc.subject, tc.credential) {
			t.Errorf("%s denied its own credential", tc.name)
		}
		for _, other := range []authz.Subject{{}, agent, human, install, delegated, runtime, run} {
			if other != tc.subject && other.MatchesCredential(tc.credential) {
				t.Errorf("%s allowed subject %+v", tc.name, other)
			}
		}
		mixed := HTTPEntry{Credentials: authz.MemberOrInstallationCredentials | authz.CredentialAgentRuntime | authz.CredentialAgentRun}
		for _, other := range []authz.CredentialSet{0, authz.CredentialMemberSession, authz.CredentialMemberToken,
			authz.CredentialInstallationToken, authz.CredentialAccountSession, authz.CredentialAgentRuntime, authz.CredentialAgentRun,
			authz.CredentialAgentRuntime | authz.CredentialAgentRun, tc.credential | authz.CredentialMemberToken} {
			if other != tc.credential && mixed.AllowsSubject(tc.subject, other) {
				t.Errorf("%s accepted credential %v", tc.name, other.Names())
			}
		}
		memberOrInstallation := HTTPEntry{Credentials: authz.MemberOrInstallationCredentials}
		if memberOrInstallation.AllowsSubject(tc.subject, tc.credential) {
			t.Errorf("member and installation entry admitted %s", tc.name)
		}
		_, err := authz.NewProjectContext(new(struct{}), tc.subject, "tenant", "project", "work_item.read")
		if !errors.Is(err, authz.ErrSubjectNotAllowed) {
			t.Errorf("work_item.read accepted %s: %v", tc.name, err)
		}
	}
}

func TestHTTPEntryMatchesOneCredentialWithExecutingSubject(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(installation, member)
	if err != nil {
		t.Fatal(err)
	}
	mixed := HTTPEntry{Credentials: authz.MemberOrInstallationCredentials | authz.CredentialAnonymous | authz.CredentialInstallationSecret}
	memberEntry := HTTPEntry{Credentials: authz.MemberCredentials}
	for _, tc := range []struct {
		name       string
		entry      HTTPEntry
		subject    authz.Subject
		credential authz.CredentialSet
		want       bool
	}{
		{"member session", mixed, member, authz.CredentialMemberSession, true},
		{"member token", memberEntry, member, authz.CredentialMemberToken, true},
		{"installation token", mixed, installation, authz.CredentialInstallationToken, true},
		{"route restriction", memberEntry, installation, authz.CredentialInstallationToken, false},
		{"member credential on installation", mixed, installation, authz.CredentialMemberToken, false},
		{"installation credential on member", mixed, member, authz.CredentialInstallationToken, false},
		{"delegation via installation token", mixed, delegated, authz.CredentialInstallationToken, false},
		{"delegation via member session", mixed, delegated, authz.CredentialMemberSession, false},
		{"multiple member credentials", mixed, member, authz.MemberCredentials, false},
		{"no credential", mixed, member, 0, false},
		{"anonymous", mixed, authz.Subject{}, authz.CredentialAnonymous, false},
		{"installation secret", mixed, installation, authz.CredentialInstallationSecret, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.entry.AllowsSubject(tc.subject, tc.credential); got != tc.want {
				t.Fatalf("allows subject: %v, want %v", got, tc.want)
			}
		})
	}
}
