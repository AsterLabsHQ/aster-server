package crossspace

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// RelationCollaborators resolve their own domain's authorization and event facts in the caller's transaction.
type RelationCollaborators struct {
	LockTenantDirectory         func(ctx context.Context, tx *sql.Tx, tenantID string) error
	RequireSpaceAdmin           func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, spaceID string) error
	RequireSpaceAccess          func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, spaceID string) error
	RequireEndpointProjectAdmin func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) error
	RequireProposalTargetRead   func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) error
	ValidateEndpoint            func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, endpoint crossspacemodel.CrossSpaceRelationEndpoint) error
	LockSpacePair               func(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string, activeOnly bool) error
	ShareActiveSpacePair        func(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string) error
	AppendEvent                 func(ctx context.Context, tx *sql.Tx, actor crossspacemodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details map[string]any) error
}
