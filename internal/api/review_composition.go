package api

import (
	"ones.local/backend/internal/app/command/reviewaction"
	"ones.local/backend/internal/domain/review"
	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewReviewService composes review commands with work item, planning, and event collaborators.
func NewReviewService(tx *platformdb.TxManager, workItems *workitem.Service) *reviewaction.Service {
	return reviewaction.NewService(tx, review.NewService(tx, workItems.ReviewCollaborators()))
}
