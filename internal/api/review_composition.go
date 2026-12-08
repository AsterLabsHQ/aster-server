package api

import (
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/review"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewReviewService connects the review domain directly to domain/workitem's
// project locks, work-item commands, deliverable hooks, and event writers.
func NewReviewService(tx *platformdb.TxManager, repo *store.Store) *review.Service {
	var hooks crossspacekit.Hooks
	if repo != nil {
		hooks = repo.CrossSpaceHooks()
	}
	workItems := newWorkItemPipelineService(tx, repo, hooks)
	return review.NewService(tx, workItems.ReviewCollaborators())
}
