package api

import (
	"ones.local/backend/internal/domain/review"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewReviewService connects the review domain to the transaction-bound project
// locks, work-item commands, deliverable bindings, and event writers.
func NewReviewService(tx *platformdb.TxManager, repo *store.Store) *review.Service {
	return review.NewService(tx, repo.ReviewCollaborators())
}
