package store

import "database/sql"

// OpenPlatformDBForTest shares the isolated database with domain fixtures.
func OpenPlatformDBForTest(repo *Store) *sql.DB { return repo.db }
