package api_test

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/definition"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

func newIdentityTestRepository(db *sql.DB, options ...store.StoreOption) (*store.Store, *domainidentity.Service) {
	tx := platformdb.NewTxManager(db)
	identity := domainidentity.NewService(tx,
		domainidentity.WithProjectMemberDeactivation(api.NewDefinitionService(tx, nil).ApplyProjectMemberDeactivation))
	repo := store.New(db, append(options,
		store.WithProjectRecordFlowWriter(definition.RecordFlowWriter()),
		store.WithReviewWriter(review.Writer()),
		store.WithSearchWriter(domainsearch.Writer()),
		store.WithWorkItemWriter(domainworkitem.Writer()),
	)...)
	return repo, identity
}

func identityTestSubject(t *testing.T, actor store.Principal) authz.Subject {
	t.Helper()
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func newDefinitionTestService(db *sql.DB, identities *domainidentity.Service, opts ...definition.Option) *definition.Service {
	return api.NewDefinitionService(platformdb.NewTxManager(db), identities, opts...)
}

func definitionActorForAPITest(t *testing.T, principal store.Principal) definition.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return definition.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func newViewsTestService(db *sql.DB, holidays ...store.RegionalHolidayReader) *domainviews.Service {
	var holidayReader store.RegionalHolidayReader
	if len(holidays) > 0 {
		holidayReader = holidays[0]
	}
	return api.NewViewsService(platformdb.NewTxManager(db), holidayReader)
}

func viewsActorForAPITest(t *testing.T, principal store.Principal) viewskit.Actor {
	t.Helper()
	return store.ViewsActor(principal)
}

func newWorkItemTestService(db *sql.DB, repo *store.Store) *domainworkitem.Service {
	return api.NewWorkItemService(platformdb.NewTxManager(db), repo)
}

func workItemActorForAPITest(t *testing.T, principal store.Principal) workitemkit.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return workitemkit.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}
