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
	service := CrossSpaceServiceForTest(repo)
	WithCrossSpaceConfiguration(service)(repo)
	WithCrossSpaceHooks(service.Hooks())(repo)
	return repo
}

// CrossSpaceServiceForTest runs extracted cross-space commands with the fixture's writers.
func CrossSpaceServiceForTest(repo *Store) *crossspacefixture.Service {
	return crossspacefixture.New(repo.db, CrossSpaceCollaborators(repo.notificationWriter))
}
