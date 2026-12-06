package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"ones.local/backend/internal/automationkit"
)

type automationCause = automationkit.Cause

func withAutomationCause(ctx context.Context, tx *sql.Tx, tenantID string, cause automationCause) context.Context {
	return automationkit.WithCause(ctx, tx, tenantID, cause)
}

func automationCauseFrom(ctx context.Context, tx *sql.Tx, tenantID string) automationCause {
	return automationkit.CauseFrom(ctx, tx, tenantID)
}

func mergeAutomationCause(a, b automationCause) automationCause {
	return automationkit.MergeCause(a, b)
}

func recordNodeActivationAutomationCause(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	record Record, attempt RecordNodeAttempt) (automationCause, error) {
	var cause automationCause
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(caused_by_automation_project_id, project_id),
		COALESCE(caused_by_automation_run_id, actor_automation_run_id, '')
		FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3)
			AND resource_type='work_item' AND event_type='work_item.node_activated'
			AND details->>'workflowId'=$4 AND details->>'nodeId'=$5 AND details->>'attempt'=$6
		ORDER BY resource_revision DESC, id DESC LIMIT 1`, tenantID, projectID, record.ID, record.WorkflowID,
		attempt.NodeID, strconv.Itoa(attempt.Attempt)).Scan(&cause.ProjectID, &cause.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return automationCause{}, nil
	}
	return cause, err
}
