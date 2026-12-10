package api

import (
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/review"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/usecase/reviewaction"
)

// NewReviewService composes review commands with work item, planning, and event collaborators.
func NewReviewService(tx *platformdb.TxManager, repo *store.Store) *reviewaction.Service {
	var hooks crossspacekit.Hooks
	if repo != nil {
		hooks = repo.CrossSpaceHooks()
	}
	workItems := newWorkItemPipelineService(tx, repo, hooks)
	return reviewaction.NewService(tx, review.NewService(tx, workItems.ReviewCollaborators()))
}
