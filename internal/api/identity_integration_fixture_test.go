package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/definition"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/planning"
	domainviews "ones.local/backend/internal/domain/views"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/tools/testworld"
)

var tenantFixtureSequence atomic.Int64

func otherTenantAdmin(t *testing.T, db *sql.DB) testworld.Actor {
	t.Helper()
	sequence := tenantFixtureSequence.Add(1)
	created, err := newIdentityTestService(db).CreateTenant(t.Context(), domainidentity.CreateTenantInput{
		Slug: fmt.Sprintf("studio-%d", sequence), Name: "另一家工作室",
		OwnerEmail: fmt.Sprintf("admin-%d@studio.example", sequence), OwnerName: "另一位管理员",
	})
	must(t, err)
	return testworld.Actor{TenantID: created.TenantID, MemberID: created.MemberID}
}

func newIdentityTestService(db *sql.DB) *domainidentity.Service {
	tx := platformdb.NewTxManager(db)
	return domainidentity.NewService(tx,
		domainidentity.WithProjectMemberDeactivation(api.NewDefinitionService(tx, nil, api.NewCrossSpaceService(db).Hooks()).ApplyProjectMemberDeactivation))
}

func identityTestSubject(t *testing.T, actor testworld.Actor) authz.Subject {
	t.Helper()
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func newDefinitionTestService(db *sql.DB, identities *domainidentity.Service, opts ...definition.Option) *definition.Service {
	return api.NewDefinitionService(platformdb.NewTxManager(db), identities, api.NewCrossSpaceService(db).Hooks(), opts...)
}

func definitionActorForAPITest(t *testing.T, principal testworld.Actor) definition.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return definition.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func newViewsTestService(db *sql.DB) *domainviews.Service {
	return api.NewViewsService(platformdb.NewTxManager(db), planning.LoadRegionalHolidayLookupTx, api.NewCrossSpaceService(db).Hooks())
}

func viewsActorForAPITest(t *testing.T, principal testworld.Actor) viewscontract.Actor {
	t.Helper()
	subject := identityTestSubject(t, principal)
	bearer, _ := principal.InstallationBearer()
	return viewscontract.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func newWorkItemTestService(db *sql.DB) *domainworkitem.Service {
	return api.NewWorkItemService(platformdb.NewTxManager(db), api.NewCrossSpaceService(db).Hooks())
}

func workItemActorForAPITest(t *testing.T, principal testworld.Actor) workitemcontract.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return workitemcontract.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func planningActorForAPITest(t *testing.T, principal testworld.Actor) planningcontract.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return planningcontract.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func createAPITestRecord(t *testing.T, workItems *domainworkitem.Service, ctx context.Context, actor testworld.Actor, projectID string, input workitemcontract.CreateWorkItemInput, key string) (workitemcontract.Record, error) {
	t.Helper()
	return workItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), projectID, input, key)
}

func updateAPITestRecord(t *testing.T, workItems *domainworkitem.Service, ctx context.Context, actor testworld.Actor, projectID, recordID string, input workitemcontract.UpdateRecordTxInput) (workitemcontract.Record, error) {
	t.Helper()
	return workItems.UpdateRecord(ctx, workItemActorForAPITest(t, actor), projectID, recordID, input)
}
