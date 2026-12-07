package store

import (
	"database/sql"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/testworld/crossspacefixture"
	"ones.local/backend/internal/testworld/reviewfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

// CrossSpaceStoreForTest composes extracted cross-space commands alongside the Store fixture.
func CrossSpaceStoreForTest(db *sql.DB, options ...StoreOption) *Store {
	return AttachCrossSpaceForTest(New(db, options...))
}

// AttachCrossSpaceForTest retains the policies and collaborators of an existing fixture.
func AttachCrossSpaceForTest(repo *Store) *Store {
	service := CrossSpaceServiceForTest(repo)
	WithCrossSpaceHooks(service.Hooks())(repo)
	return repo
}

// CrossSpaceServiceForTest runs extracted cross-space commands with the fixture's writers.
func CrossSpaceServiceForTest(repo *Store) *crossspacefixture.Service {
	if repo.reviewWriter.MoveReviewIssueGates == nil {
		repo.reviewWriter = reviewfixture.DomainWriter()
	}
	if repo.workItemWriter.AttachmentClaims == nil {
		repo.workItemWriter = workitemfixture.DomainWriter()
	}
	return crossspacefixture.New(repo.db, CrossSpaceCollaborators(repo.notificationWriter, repo.reviewWriter, repo.searchWriter, repo.recordFlowWriter, repo.workItemWriter))
}

// CrossSpaceActorForTest retains the credential proof held by a Store fixture principal.
func CrossSpaceActorForTest(principal Principal) crossspacekit.Actor {
	return crossSpaceActor(principal)
}
