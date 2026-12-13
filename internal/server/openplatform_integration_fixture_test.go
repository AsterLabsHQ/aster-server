package server_test

import (
	"database/sql"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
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
