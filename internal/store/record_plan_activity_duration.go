package store

import "context"

type RecordPlanPlannedDuration struct {
	Workdays *int `json:"workdays,omitempty"`
}

type recordPlanAppliedDuration struct {
	Before *int `json:"before"`
}

func equalRecordPlanDuration(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func projectRecordPlanPlannedDurations(ctx context.Context, access recordAccess, rows []RecordPlanRow) error {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Kind == "task" || row.Kind == "node" {
			ids = append(ids, row.RecordID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	values, err := queryRows(ctx, access.tx, func(row scanner) (RecordPlanRow, error) {
		var id, node string
		var days int
		err := row.Scan(&id, &node, &days)
		return RecordPlanRow{ID: (planActivityEndpoint{recordID: id, nodeID: node}).id(), PlannedDurationWorkdays: &days}, err
	}, `SELECT d.record_id, d.node_id, d.workdays
		FROM record_plan_activity_durations d JOIN records r
		ON (r.tenant_id, r.project_id, r.id) = (d.tenant_id, d.project_id, d.record_id)
		WHERE (d.tenant_id, d.project_id) = ($1, $2) AND d.record_id = ANY($3::uuid[])
		AND (d.node_id = '' OR (d.flow_config_revision, d.flow_key, d.workflow_epoch) =
			(r.flow_config_revision, r.flow_key, `+recordWorkflowEpochForRecordSQL+`))`,
		access.actor.TenantID, access.projectID, ids)
	if err != nil {
		return err
	}
	byID := indexBy(values, func(row RecordPlanRow) string { return row.ID })
	for i := range rows {
		rows[i].PlannedDurationWorkdays = byID[rows[i].ID].PlannedDurationWorkdays
	}
	return nil
}

func saveRecordPlanPlannedDuration(ctx context.Context, access recordAccess, row RecordPlanRow, days *int) error {
	actor := access.actor
	if days == nil {
		_, err := access.tx.ExecContext(ctx, `DELETE FROM record_plan_activity_durations d USING records r
			WHERE (r.tenant_id, r.project_id, r.id) = (d.tenant_id, d.project_id, d.record_id)
			AND (d.tenant_id, d.project_id, d.record_id, d.node_id) = ($1, $2, $3, $4)
			AND (d.node_id = '' OR (d.flow_config_revision, d.flow_key, d.workflow_epoch) =
				(r.flow_config_revision, r.flow_key, `+recordWorkflowEpochForRecordSQL+`))`,
			actor.TenantID, access.projectID, row.RecordID, row.NodeID)
		return err
	}
	_, err := access.tx.ExecContext(ctx, `INSERT INTO record_plan_activity_durations
		(tenant_id, project_id, record_id, node_id, flow_config_revision, flow_key, workflow_epoch, workdays)
		SELECT r.tenant_id, r.project_id, r.id, $4,
			CASE WHEN $4 = '' THEN 0 ELSE r.flow_config_revision END,
			CASE WHEN $4 = '' THEN '' ELSE r.flow_key END,
			CASE WHEN $4 = '' THEN 0 ELSE `+recordWorkflowEpochForRecordSQL+` END, $5
		FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)
		ON CONFLICT (tenant_id, project_id, record_id, node_id, flow_config_revision, flow_key, workflow_epoch) DO UPDATE SET workdays = EXCLUDED.workdays`,
		actor.TenantID, access.projectID, row.RecordID, row.NodeID, *days)
	return err
}
