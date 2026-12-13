package crossspace

import (
	"context"
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// SyncCollaborators resolve definition catalogs in the caller's transaction.
type SyncCollaborators struct {
	LoadSyncCatalog     func(context.Context, *sql.Tx, string, crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.SyncCatalog, error)
	LoadFlowCatalog     func(context.Context, *sql.Tx, string, crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.FlowCatalog, error)
	LoadNodeSyncCatalog func(context.Context, *sql.Tx, string, crossspacemodel.CrossSpaceRelationEndpoint) (crossspacemodel.NodeSyncCatalog, error)
}
