package store

import (
	"context"
	"database/sql"
	"ones.local/backend/internal/crossspacekit"
)

func crossSpaceSyncCollaborators() crossspacekit.SyncCollaborators {
	return crossspacekit.SyncCollaborators{
		LoadSyncCatalog: func(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossspacekit.SyncCatalog, error) {
			catalog, err := loadCrossSpaceSyncCatalog(ctx, tx, tenantID, endpoint)
			return catalog.value(), err
		},
		LoadFlowCatalog: func(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossspacekit.FlowCatalog, error) {
			catalog, err := loadCrossSpaceFlowCatalog(ctx, tx, tenantID, endpoint)
			return catalog.value(), err
		},
		LoadNodeSyncCatalog: func(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (crossspacekit.NodeSyncCatalog, error) {
			catalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, tenantID, endpoint)
			return catalog.value(), err
		},
	}
}
