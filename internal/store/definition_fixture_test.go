package store_test

import (
	"database/sql"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/searchfixture"
)

func definitionServiceForTest(repo *store.Store) *definitionfixture.Service {
	return store.DefinitionServiceForTest(repo)
}

func definitionActorForTest(principal store.Principal) definitionfixture.Actor {
	return store.DefinitionActorForTest(principal)
}

func newDefinitionTestStore(conn *sql.DB, options ...store.StoreOption) *store.Store {
	return store.New(conn, append(options,
		store.WithProjectRecordFlowWriter(definitionfixture.RecordFlowWriter()),
		store.WithSearchWriter(searchfixture.Writer()),
	)...)
}
