package identity_test

import (
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

var tenantFixtureSequence atomic.Int64

func otherTenantAdmin(t *testing.T, db *sql.DB) testworld.Actor {
	t.Helper()
	sequence := tenantFixtureSequence.Add(1)
	created, err := identity.NewService(platformdb.NewTxManager(db)).CreateTenant(t.Context(), identity.CreateTenantInput{
		Slug: fmt.Sprintf("studio-%d", sequence), Name: "另一家工作室",
		AdminLogin: fmt.Sprintf("admin-%d@studio.example", sequence), AdminName: "另一位管理员",
	})
	mustIdentity(t, err)
	return testworld.Actor{TenantID: created.TenantID, MemberID: created.Setup.MemberID}
}

func identitySubjectForTest(actor testworld.Actor) authz.Subject {
	subject, _ := actor.AuthorizationSubject()
	return subject
}

func requireIdentityStatus(t *testing.T, err error, status int) {
	t.Helper()
	public, ok := errs.As(err)
	if !ok || public.Status != status {
		t.Fatalf("got error %v, want status %d", err, status)
	}
}
