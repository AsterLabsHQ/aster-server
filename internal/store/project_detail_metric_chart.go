package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/definitionkit/configengine"
)

const MaxProjectDetailMetricCharts = configengine.MaxProjectDetailMetricCharts

const (
	projectDetailMetricHierarchyChildren = configengine.ProjectDetailMetricHierarchyChildren
	projectDetailMetricRelation          = configengine.ProjectDetailMetricRelation
	projectDetailMetricNodeSubtasks      = configengine.ProjectDetailMetricNodeSubtasks
)

func loadProjectDetailMetricChartIDs(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT chart_key,id FROM project_type_detail_chart_ids
		WHERE (tenant_id,project_id,type_id)=($1,$2,$3)`, tenantID, projectID, typeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(map[string]string)
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return nil, err
		}
		ids[key] = id
	}
	return ids, rows.Err()
}
