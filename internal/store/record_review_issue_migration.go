package store

import (
	"context"
	"encoding/json"
)

type recordReviewIssueGateMove struct {
	SourceNodeID string `json:"source_node_id"`
	TargetNodeID string `json:"target_node_id"`
	FromAttempt  int    `json:"from_attempt"`
}

func (scope recordWorkflowMigrationScope) planReviewIssueGateMoves(ctx context.Context, entry *recordWorkflowMigrationEntry,
	previous recordNodeState, explicit []RecordWorkflowMigrationNodeMapping,
) error {
	if entry.flow.NodeFlow == nil {
		return nil
	}
	explicitBySource := indexBy(explicit, func(mapping RecordWorkflowMigrationNodeMapping) string { return mapping.SourceNodeID })
	targetNodes := indexBy(entry.flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	previousAttempts, nextAttempts := previous.currentAttempts(), entry.state.currentAttempts()
	sameWorkflow := entry.item.SourceWorkflowID == entry.item.TargetWorkflowID
	for _, change := range entry.item.NodeChanges {
		from, to := change.SourceNodeID, change.TargetNodeID
		if from == "" || to == "" || (!sameWorkflow && explicitBySource[from].TargetNodeID != to) {
			continue
		}
		// A mapped node can still be waiting to open after migration.
		fromAttempt := entry.state.nextAttempt(to)
		if index, active := nextAttempts[to]; active {
			fromAttempt = entry.state.Attempts[index].Attempt
		}
		if node := targetNodes[to]; change.Disposition == migratedNodeCarried &&
			node.Issues != nil && node.Issues.BlockCompletion == ReviewIssuesBlockOpen {
			origin := previous.Attempts[previousAttempts[from]]
			if err := scope.access.requireNoOpenReviewIssues(ctx, entry.before.ID, from, origin.Attempt); err != nil {
				return err
			}
		}
		entry.reviewIssueGateMoves = append(entry.reviewIssueGateMoves, recordReviewIssueGateMove{
			SourceNodeID: from, TargetNodeID: to, FromAttempt: fromAttempt,
		})
	}
	return nil
}

// The migration receipt has already been inserted. Attach the old obligations
// to the new workflow visit and retain their immutable creation origins.
func (scope recordWorkflowMigrationScope) moveReviewIssueGates(ctx context.Context, entry recordWorkflowMigrationEntry) error {
	if len(entry.reviewIssueGateMoves) == 0 {
		return nil
	}
	moves, err := json.Marshal(entry.reviewIssueGateMoves)
	if err != nil {
		return err
	}
	_, err = scope.access.tx.ExecContext(ctx, `UPDATE record_review_issues receipt
		SET gate_node_id=move.target_node_id,gate_workflow_epoch=$4,gate_from_attempt=move.from_attempt
		FROM jsonb_to_recordset($5::jsonb) move(source_node_id text,target_node_id text,from_attempt integer)
		WHERE (receipt.tenant_id,receipt.project_id,receipt.source_record_id,receipt.gate_node_id)=($1,$2,$3,move.source_node_id)
			AND receipt.gate_workflow_epoch=(SELECT COALESCE(max(record_revision),0) FROM record_workflow_migrations
				WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND record_revision<$4)`,
		scope.access.actor.TenantID, scope.access.projectID, entry.before.ID, entry.after.Revision, string(moves))
	return err
}
