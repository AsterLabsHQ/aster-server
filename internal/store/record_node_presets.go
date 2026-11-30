package store

import (
	"context"
	"database/sql"
)

// A published preset becomes an editable instance edge. Runtime always uses
// these rows, even after an instance removes or retypes one of its presets.
func insertRecordNodePresets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, flow ProjectNodeFlow) error {
	if len(flow.ActivityDependencies) == 0 {
		return nil
	}
	targets := make([]string, 0, len(flow.ActivityDependencies))
	predecessors := make([]string, 0, len(flow.ActivityDependencies))
	kinds := make([]string, 0, len(flow.ActivityDependencies))
	scheduleLinks := make([]bool, 0, len(flow.ActivityDependencies))
	for _, edge := range flow.ActivityDependencies {
		targets = append(targets, edge.TargetNodeID)
		predecessors = append(predecessors, edge.PredecessorNodeID)
		kinds = append(kinds, edge.Kind)
		scheduleLinks = append(scheduleLinks, scheduleLinkEnabled(edge.ScheduleLinked))
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
		(tenant_id,project_id,root_record_id,target_record_id,target_node_id,predecessor_record_id,predecessor_node_id,kind,schedule_linked)
		SELECT $1,$2,$3,$3,p.target,$3,p.predecessor,p.kind,p.schedule_linked
		FROM unnest($4::text[], $5::text[], $6::text[], $7::boolean[]) AS p(target,predecessor,kind,schedule_linked)`,
		tenantID, projectID, recordID, targets, predecessors, kinds, scheduleLinks)
	return err
}

func presetNodeStartBlocks(flow ProjectNodeFlow, state recordNodeState, current map[string]int) map[string]bool {
	var blocked map[string]bool
	for _, edge := range flow.ActivityDependencies {
		if edge.Kind == taskDependencyFinishToStart && !presetNodeCompleted(state, current, edge.PredecessorNodeID) {
			if blocked == nil {
				blocked = make(map[string]bool)
			}
			blocked[edge.TargetNodeID] = true
		}
	}
	return blocked
}

func presetNodeCompleted(state recordNodeState, current map[string]int, nodeID string) bool {
	index, exists := current[nodeID]
	return exists && state.Attempts[index].State == nodeCompleted
}
