package workitem

import (
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewReviewRepo connects review writes to their transaction-scoped collaborators.
func NewReviewRepo(tx *platformdb.TxManager, workItems *workitem.Service) *review.Service {
	return review.NewService(tx, workItems.ReviewCollaborators())
}
