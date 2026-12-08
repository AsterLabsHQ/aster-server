package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/testworld/crossspacefixture"
	"ones.local/backend/internal/testworld/reviewfixture"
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
	workItems := WorkItemServiceForTest(repo)
	if repo.workItemWriter.RecordPipeline == nil {
		mergeWorkItemWriter(&repo.workItemWriter, workItems.Writer())
	}
	collaborators := CrossSpaceCollaborators(repo.notificationWriter, repo.reviewWriter, repo.searchWriter, repo.recordFlowWriter, repo.workItemWriter)
	collaborators.Worker = workItems.CrossSpaceWorkerCollaborators()
	collaborators.LoadClosedReviewGate = func(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (crossspacekit.ReviewGate, error) {
		gate, err := repo.reviewWriter.LoadClosedReviewGate(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return crossspacekit.ReviewGate{}, err
		}
		return crossspacekit.ReviewGate(gate), nil
	}
	return crossspacefixture.New(repo.db, collaborators)
}

// CrossSpaceActorForTest retains the credential proof held by a Store fixture principal.
func CrossSpaceActorForTest(principal Principal) crossspacekit.Actor {
	return crossSpaceActor(principal)
}
