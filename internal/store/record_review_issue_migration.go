package store

import (
	"context"

	"ones.local/backend/internal/reviewkit"
)

type recordReviewIssueGateMove = reviewkit.ReviewIssueGateMove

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
	move := reviewkit.WriterFrom(ctx).MoveReviewIssueGates
	if move == nil {
		var hasRows bool
		if err := scope.access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)
		)`, scope.access.actor.TenantID, scope.access.projectID, entry.before.ID).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			return errMissingReviewWriter
		}
		return nil
	}
	return move(ctx, scope.access.tx, reviewkit.MoveReviewIssueGatesInput{
		TenantID:         scope.access.actor.TenantID,
		ProjectID:        scope.access.projectID,
		SourceRecordID:   entry.before.ID,
		NewWorkflowEpoch: entry.after.Revision,
		Moves:            entry.reviewIssueGateMoves,
	})
}
