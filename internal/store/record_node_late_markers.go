package store

import (
	"context"
	"slices"
	"time"
)

func projectRecordNodeLateMarkers(ctx context.Context, access recordAccess, recordID string, state recordNodeState, nodes []RecordNode) error {
	if !slices.ContainsFunc(nodes, func(node RecordNode) bool { return node.State == nodeCompleted }) {
		return nil
	}
	type scheduledNode struct {
		nodeID, zone string
		dueDate      time.Time
	}
	dates, err := queryRows(ctx, access.tx, func(row scanner) (scheduledNode, error) {
		var date scheduledNode
		err := row.Scan(&date.nodeID, &date.zone, &date.dueDate)
		return date, err
	}, `SELECT plan.node_id, s.base_time_zone, plan.due_date FROM records item
		JOIN automation_record_node_dates plan ON
            (item.tenant_id, item.project_id, item.id, item.flow_key, item.flow_config_revision) =
            (plan.tenant_id, plan.project_id, plan.record_id, plan.flow_key, plan.flow_config_revision)
            AND plan.due_date IS NOT NULL
		JOIN projects p ON (p.tenant_id, p.id) = (item.tenant_id, item.project_id)
		JOIN spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id)
		WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3) AND s.show_late_nodes`,
		access.actor.TenantID, access.projectID, recordID)
	if err != nil || len(dates) == 0 {
		return err
	}
	location, err := time.LoadLocation(dates[0].zone)
	if err != nil {
		return err
	}
	schedules := indexBy(dates, func(item scheduledNode) string { return item.nodeID })
	attempts := state.currentAttempts()
	for i := range nodes {
		node := &nodes[i]
		if node.State != nodeCompleted {
			continue
		}
		index, hasAttempt := attempts[node.NodeID]
		scheduled, hasDate := schedules[node.NodeID]
		if hasAttempt && hasDate {
			completed := state.Attempts[index].ClosedAt
			node.FinishedLate = completed != nil && completed.In(location).Format(time.DateOnly) > scheduled.dueDate.Format(time.DateOnly)
		}
	}
	return nil
}
