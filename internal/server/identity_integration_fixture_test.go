package server_test

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
)

var tenantFixtureSequence atomic.Int64

func otherTenantAdmin(t *testing.T, db *sql.DB) testworld.Actor {
	t.Helper()
	sequence := tenantFixtureSequence.Add(1)
	created, err := newIdentityTestService(db).CreateTenant(t.Context(), identitydata.CreateTenantInput{
		Slug: fmt.Sprintf("studio-%d", sequence), Name: "另一家工作室",
		OwnerEmail: fmt.Sprintf("admin-%d@studio.example", sequence), OwnerName: "另一位管理员",
	})
	must(t, err)
	return testworld.Actor{TenantID: created.TenantID, MemberID: created.MemberID}
}

func newIdentityTestService(db *sql.DB) *identitydata.Service {
	tx := platformdb.NewTxManager(db)
	hooks := datafixture.NewCrossSpaceService(db).Hooks()
	return membership.NewIdentityRepo(tx, membership.NewProjectMemberCleanup(hooks))
}

func identityTestSubject(t *testing.T, actor testworld.Actor) authz.Subject {
	t.Helper()
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func newDefinitionTestService(db *sql.DB, identities *identitydata.Service, opts ...definition.Option) *definition.Service {
	return datafixture.NewDefinitionService(platformdb.NewTxManager(db), identities, datafixture.NewCrossSpaceService(db).Hooks(), opts...)
}

func definitionActorForAPITest(t *testing.T, principal testworld.Actor) definitionbiz.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return definitionbiz.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func newViewsTestService(db *sql.DB) *viewsdata.Service {
	return insightsproviders.NewViewsService(platformdb.NewTxManager(db), planning.LoadRegionalHolidayLookupTx, datafixture.NewCrossSpaceService(db).Hooks())
}

func viewsActorForAPITest(t *testing.T, principal testworld.Actor) viewsmodel.Actor {
	t.Helper()
	subject := identityTestSubject(t, principal)
	bearer, _ := principal.InstallationBearer()
	return viewsmodel.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func newWorkItemTestService(db *sql.DB) *workitemdata.Service {
	return datafixture.NewWorkItemService(platformdb.NewTxManager(db), datafixture.NewCrossSpaceService(db).Hooks())
}

func workItemActorForAPITest(t *testing.T, principal testworld.Actor) workitemmodel.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return workitemmodel.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func planningActorForAPITest(t *testing.T, principal testworld.Actor) planningmodel.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return planningmodel.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func createAPITestRecord(t *testing.T, workItems *workitemdata.Service, ctx context.Context, actor testworld.Actor, projectID string, input workitemmodel.CreateWorkItemInput, key string) (workitemmodel.Record, error) {
	t.Helper()
	return workItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), projectID, input, key)
}

func updateAPITestRecord(t *testing.T, workItems *workitemdata.Service, ctx context.Context, actor testworld.Actor, projectID, recordID string, input workitemtx.UpdateRecordTxInput) (workitemmodel.Record, error) {
	t.Helper()
	return workItems.UpdateRecord(ctx, workItemActorForAPITest(t, actor), projectID, recordID, input)
}
