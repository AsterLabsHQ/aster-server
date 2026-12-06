package api_test

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/definition"
	domainidentity "ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

func newIdentityTestRepository(db *sql.DB, options ...store.StoreOption) (*store.Store, *domainidentity.Service) {
	identity := domainidentity.NewService(platformdb.NewTxManager(db),
		domainidentity.WithProjectMemberDeactivation(store.ApplyProjectMemberDeactivation))
	spaces := api.NewDefinitionService(platformdb.NewTxManager(db), identity)
	repo := store.New(db, append(options, store.WithSpaceAuditWriter(definition.AppendSpaceEventTx), api.WithSpaceCommands(spaces))...)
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
