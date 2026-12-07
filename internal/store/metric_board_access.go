package store

import (
	"context"
	"database/sql"
)

func lockMetricBoardGroupCollaborator(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard) error {
	groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT group_id FROM metric_board_group_grants WHERE (tenant_id,board_id)=($1,$2) AND role='collaborator'`,
		actor.TenantID, board.ID)
	if err != nil {
		return err
	}
	scope := permissionGroupScope{projectID: board.ProjectID}
	if board.ProjectID == "" {
		scope.spaceID = board.SpaceID
	}
	allowed, err := matchesPermissionGroup(ctx, tx, actor, scope, groups, true)
	if err != nil {
		return err
	}
	if !allowed {
		return metricBoardAdminError(board.MetricBoardScope, true)
	}
	return nil
}
