package store

import "database/sql"

// IdentityDBForTest shares the integration test's isolated database with
// the identity service.
func IdentityDBForTest(repo *Store) *sql.DB { return repo.db }
