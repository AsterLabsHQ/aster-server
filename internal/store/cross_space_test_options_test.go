package store

import (
	"database/sql"

	"ones.local/backend/internal/testworld/crossspacefixture"
)

// CrossSpaceStoreForTest composes extracted cross-space commands alongside the Store fixture.
func CrossSpaceStoreForTest(db *sql.DB, options ...StoreOption) *Store {
	return AttachCrossSpaceForTest(New(db, options...))
}

// AttachCrossSpaceForTest retains the policies and collaborators of an existing fixture.
func AttachCrossSpaceForTest(repo *Store) *Store {
	WithCrossSpaceConfiguration(crossspacefixture.New(repo.db, CrossSpaceCollaborators()))(repo)
	return repo
}
