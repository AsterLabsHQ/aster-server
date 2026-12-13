package workitem

const (
	WorkTimeEntryRecordMatch    = `(e.tenant_id,e.project_id,e.record_id)=(r.tenant_id,r.project_id,r.id)`
	ActiveRecordNodeWorkTimeSQL = `(SELECT current_attempt.attempt FROM record_node_attempts current_attempt
	WHERE (current_attempt.tenant_id,current_attempt.project_id,current_attempt.record_id)=(r.tenant_id,r.project_id,r.id)
	AND current_attempt.snapshot->>'state'='active' AND current_attempt.current_node_id=`

	RecordWorkflowEpochForRecordSQL = `COALESCE((SELECT max(m.record_revision) FROM record_workflow_migrations m
	WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)),0)`
)
