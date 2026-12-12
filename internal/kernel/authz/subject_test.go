package authz

import (
	"database/sql"
	"errors"
	"testing"
)

func TestSubjectCoordinatesAndDelegation(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	if member.Kind() != Member || member.TenantID() != "tenant" || member.MemberID() != "member" ||
		member.ApplicationID() != "" || member.InstallationID() != "" || member.RepresentedMemberID() != "" {
		t.Fatalf("member coordinates: %+v", member)
	}
	installation, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	if installation.Kind() != Installation || installation.TenantID() != "tenant" ||
		installation.ApplicationID() != "app" || installation.InstallationID() != "installation" ||
		installation.MemberID() != "" || installation.RepresentedMemberID() != "" {
		t.Fatalf("installation coordinates: %+v", installation)
	}
	delegated, err := NewDelegatedSubject(installation, member)
	if err != nil {
		t.Fatal(err)
	}
	if delegated.Kind() != Delegated || delegated.TenantID() != "tenant" ||
		delegated.ApplicationID() != "app" || delegated.InstallationID() != "installation" ||
		delegated.MemberID() != "" || delegated.RepresentedMemberID() != "member" {
		t.Fatalf("delegated coordinates: %+v", delegated)
	}
	otherTenant, err := NewMemberSubject("other-tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]Subject{
		{{}, member}, {installation, {}}, {member, installation},
		{installation, installation}, {delegated, member}, {installation, delegated},
		{installation, otherTenant},
	} {
		if subject, err := NewDelegatedSubject(pair[0], pair[1]); subject != (Subject{}) || !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("invalid delegated identity from %+v: %+v, %v", pair, subject, err)
		}
	}
}

func TestSubjectConstructorsRejectMissingCoordinates(t *testing.T) {
	for _, ids := range [][2]string{{"", "member"}, {"tenant", ""}, {" tenant", "member"}} {
		if subject, err := NewMemberSubject(ids[0], ids[1]); subject != (Subject{}) || !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("invalid member identity from %q: %+v, %v", ids, subject, err)
		}
	}
	for _, ids := range [][3]string{{"", "app", "installation"}, {"tenant", "", "installation"}, {"tenant", "app", ""}} {
		if subject, err := NewInstallationSubject(ids[0], ids[1], ids[2]); subject != (Subject{}) || !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("invalid installation identity from %q: %+v, %v", ids, subject, err)
		}
	}
}

func TestHTTPEntryMatchesOneCredentialWithExecutingSubject(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := NewDelegatedSubject(installation, member)
	if err != nil {
		t.Fatal(err)
	}
	mixed := HTTPEntry{Credentials: MemberOrInstallationCredentials | CredentialAnonymous | CredentialInstallationSecret}
	memberEntry := HTTPEntry{Credentials: MemberCredentials}
	for _, tc := range []struct {
		name       string
		entry      HTTPEntry
		subject    Subject
		credential CredentialSet
		want       bool
	}{
		{"member session", mixed, member, CredentialMemberSession, true},
		{"member token", memberEntry, member, CredentialMemberToken, true},
		{"installation token", mixed, installation, CredentialInstallationToken, true},
		{"route restriction", memberEntry, installation, CredentialInstallationToken, false},
		{"member credential on installation", mixed, installation, CredentialMemberToken, false},
		{"installation credential on member", mixed, member, CredentialInstallationToken, false},
		{"delegation via installation token", mixed, delegated, CredentialInstallationToken, false},
		{"delegation via member session", mixed, delegated, CredentialMemberSession, false},
		{"multiple member credentials", mixed, member, MemberCredentials, false},
		{"no credential", mixed, member, 0, false},
		{"anonymous", mixed, Subject{}, CredentialAnonymous, false},
		{"installation secret", mixed, installation, CredentialInstallationSecret, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.entry.AllowsSubject(tc.subject, tc.credential); got != tc.want {
				t.Fatalf("allows subject: %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAuthorizationContextBindsTransactionAndPermissionPoint(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := NewDelegatedSubject(installation, member)
	if err != nil {
		t.Fatal(err)
	}

	tx := new(sql.Tx)
	context, err := NewProjectContext(tx, installation, "tenant", "project", "work_item.read")
	if err != nil {
		t.Fatal(err)
	}
	if context.Transaction() != tx || context.Subject() != installation || context.ProjectID() != "project" ||
		context.Permission().ID() != "work_item.read" {
		t.Fatalf("unexpected authorization context: %+v", context)
	}
	if context, err := NewProjectContext(tx, member, "tenant", "project", "record_plan_draft.publish"); err != nil || context.Subject() != member {
		t.Fatalf("member publish context: %+v, %v", context, err)
	}
	for _, tc := range []struct {
		tx         *sql.Tx
		subject    Subject
		tenant     string
		project    string
		permission string
		want       error
	}{
		{nil, member, "tenant", "project", "work_item.read", ErrInvalidContext},
		{tx, Subject{}, "tenant", "project", "work_item.read", ErrInvalidContext},
		{tx, member, "tenant", "", "work_item.read", ErrInvalidContext},
		{tx, member, "other-tenant", "project", "work_item.read", ErrInvalidContext},
		{tx, member, "tenant", "project", "unknown.read", ErrInvalidContext},
		{tx, installation, "tenant", "project", "record_plan_draft.publish", ErrSubjectNotAllowed},
		{tx, delegated, "tenant", "project", "work_item.read", ErrSubjectNotAllowed},
	} {
		if context, err := NewProjectContext(tc.tx, tc.subject, tc.tenant, tc.project, tc.permission); context != (Context{}) || !errors.Is(err, tc.want) {
			t.Errorf("context for subject %v and permission %q: %+v, %v, want %v", tc.subject.Kind(), tc.permission, context, err, tc.want)
		}
	}
}

func TestProjectPublicAudienceBoundsRendering(t *testing.T) {
	projects := []string{"project-b", "project-a", "project-b"}
	audience, err := NewProjectPublicAudience("tenant", projects)
	if err != nil {
		t.Fatal(err)
	}
	projects[0] = "project-other"
	if !audience.Allows("tenant", "project-a") || !audience.Allows("tenant", "project-b") ||
		audience.Allows("other-tenant", "project-a") || audience.Allows("tenant", "project-other") ||
		(ProjectPublicAudience{}).Allows("", "") {
		t.Fatal("unexpected permitted projects for public view")
	}
	for _, ids := range [][]string{nil, {}, {"project", ""}} {
		if _, err := NewProjectPublicAudience("tenant", ids); !errors.Is(err, ErrInvalidProjectPublicAudience) {
			t.Errorf("invalid projects %v: %v", ids, err)
		}
	}
	if _, err := NewProjectPublicAudience("", []string{"project-a"}); !errors.Is(err, ErrInvalidProjectPublicAudience) {
		t.Errorf("invalid audience tenant: %v", err)
	}
}
