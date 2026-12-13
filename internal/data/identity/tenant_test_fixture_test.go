package identity_test

import (
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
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
		OwnerEmail: fmt.Sprintf("admin-%d@studio.example", sequence), OwnerName: "另一位管理员",
	})
	mustIdentity(t, err)
	return testworld.Actor{TenantID: created.TenantID, MemberID: created.MemberID}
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
