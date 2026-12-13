package views

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Reader defines read-only views queries.
type Reader interface {
	Views(ctx context.Context, subject authz.Subject, projectID string) ([]ProjectViewSettings, error)
	View(ctx context.Context, subject authz.Subject, projectID, viewID string) (ProjectViewSettings, error)
	QueryProjectViewTree(ctx context.Context, caller Caller, projectID, viewID string, input TreeQuery) (TreePage, error)
}
