package crossspace

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// CandidateScopeEvaluator checks the two relation endpoints and any prospective field patch.
type CandidateScopeEvaluator func(context.Context, *sql.Tx, string, string, crossspacemodel.LinkRecord, crossspacemodel.LinkRecord, bool, string, []byte) (bool, error)

// LinkWriteCollaborators operates on work item, project, and event facts in the caller's transaction.
type LinkWriteCollaborators struct {
	LockWriteProjects         func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projects []string) (map[string]int64, error)
	RequireWorkItemWriteScope func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID string) error
	RequireWorkItemReadScope  func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor) error
	ReadProjectConfigRevision func(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (int64, error)
	RequireVisibleWorkItem    func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string) error
	LoadWritableWorkItem      func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, fresh bool) (crossspacemodel.LinkRecord, error)
	ResolveWriteView          func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard) (crossspacemodel.LinkView, error)
	RequireWorkItemFilter     func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, filter *crossspacemodel.CrossSpaceRelatedViewFilter) error
	RequireViewWriteFilter    func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID, viewID string, targets []crossspacemodel.RelatedViewAttachTarget) error
	PlanFieldAdjustment       func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, recordID string, revision int64, filter *crossspacemodel.CrossSpaceRelatedViewFilter) (crossspacemodel.LinkFieldAdjustment, error)
	AppendLinkEvent           func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, eventType, linkID string, data crossspacemodel.LinkEvent) error
}
