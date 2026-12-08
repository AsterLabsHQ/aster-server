package store_test

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/importexportfixture"
)

func importExportServiceForTest(db *sql.DB, repo *store.Store) *importexportfixture.Service {
	return importexportfixture.New(db, store.ImportExportProjectCollaborators(workItemServiceForTest(repo).Pipeline()), repo.ImportExportExecutionCollaborators())
}

func importExportActorForTest(t *testing.T, principal store.Principal) importexportfixture.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	must(t, err)
	actor := importexportfixture.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		bearer, err := principal.InstallationBearer()
		must(t, err)
		actor.Bearer = bearer
	}
	return actor
}
