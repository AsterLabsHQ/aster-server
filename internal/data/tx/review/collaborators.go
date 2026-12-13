package review

import (
	"context"
	"database/sql"

	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
)

// Collaborators delegates work-item, planning-deliverable, project-lock, and event-outbox
// operations to their owning contexts inside the review service's transaction.
type Collaborators struct {
	WithEventHooks               func(context.Context) context.Context
	NormalizeTitle               func(string) (string, error)
	NormalizeAssignees           func([]string) ([]string, error)
	BeginCompleteReviewNodeWrite func(ctx context.Context, tx *sql.Tx, actor reviewmodel.Actor, projectID, recordID, nodeID string, attempt int, purpose reviewmodel.RevisionPurpose) (reviewmodel.ReviewNodeWriteScope, error)
	BeginReviewIssueWrite        func(ctx context.Context, tx *sql.Tx, actor reviewmodel.Actor, projectID, recordID, nodeID string, attempt int, shared bool) (reviewmodel.ReviewNodeWriteScope, error)
	AuthorizeReviewIssueRead     func(ctx context.Context, tx *sql.Tx, actor reviewmodel.Actor, projectID, recordID string) (reviewmodel.ReviewIssueReadScope, error)
}
