package store

import "context"

const (
	recordNodeWorkTimeRequiredCode = "node_work_time_required"
	workTimeEntryRecordMatch       = `(e.tenant_id,e.project_id,e.record_id)=(r.tenant_id,r.project_id,r.id)`
)

// Callers supply a bound node ID expression. The selected attempt belongs to
// the same record and is active in its current, non-invalidated workflow state.
const activeRecordNodeWorkTimeAttemptSQL = `(SELECT current_attempt.attempt FROM record_node_attempts current_attempt
	WHERE (current_attempt.tenant_id,current_attempt.project_id,current_attempt.record_id)=(r.tenant_id,r.project_id,r.id)
	AND current_attempt.snapshot->>'state'='active' AND current_attempt.current_node_id=`

func recordNodeWorkTimeRequired() error {
	return conflict(recordNodeWorkTimeRequiredCode, "完成此节点前须先登记本轮实际工时")
}

func (access recordAccess) requireRecordNodeWorkTime(ctx context.Context, recordID string, node ProjectWorkflowNode, attempt int) error {
	if !node.RequireActualWorkTime {
		return nil
	}
	var exists bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM records r JOIN work_time_entries e ON `+workTimeEntryRecordMatch+`
		WHERE (r.tenant_id,r.project_id,r.id,e.node_id,e.node_attempt)=($1,$2,$3,$4,$5)
		AND e.voided_at IS NULL AND e.node_attempt=`+activeRecordNodeWorkTimeAttemptSQL+`$4)
		AND (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=
			(r.flow_config_revision,r.type_id,r.flow_key,`+recordWorkflowEpochForRecordSQL+`)
	)`, access.actor.TenantID, access.projectID, recordID, node.ID, attempt).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return recordNodeWorkTimeRequired()
	}
	return nil
}
