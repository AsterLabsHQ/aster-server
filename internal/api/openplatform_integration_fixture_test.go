package api_test

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/tools/testworld"
)

func newOpenPlatformTestService(db *sql.DB) *openplatform.Service {
	return openplatform.NewService(platformdb.NewTxManager(db))
}

func openPlatformTestSubject(t *testing.T, actor testworld.Actor) authz.Subject {
	t.Helper()
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	return subject
}
