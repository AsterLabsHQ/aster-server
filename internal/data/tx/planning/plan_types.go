package planning

const (
	RecordWorkflowEpochForRecordSQL = `COALESCE((SELECT max(m.record_revision) FROM record_workflow_migrations m
	WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)),0)`

	// CurrentRecordTaskNodeScopeSQL matches the published parent flow and its
	// current workflow visit so migrating away and back cannot restore prior node bindings.
	CurrentRecordTaskNodeScopeSQL = `(binding.tenant_id,binding.project_id,binding.owner_id,binding.owner_flow_revision,binding.owner_flow_key,binding.owner_workflow_epoch)
	= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,` + RecordWorkflowEpochForRecordSQL + `)`

	PlanActivityPredecessorFlowSQL = `LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`

	planActivityAuditAutomationCauseSQL = `COALESCE(audit.caused_by_automation_project_id, audit.project_id) AS project_id,
	COALESCE(audit.caused_by_automation_run_id, audit.actor_automation_run_id) AS run_id`
)

func planActivityAuditRecordScopeSQL(recordAlias string) string {
	return `(audit.tenant_id, audit.project_id, audit.resource_id) = (` + recordAlias + `.tenant_id, ` + recordAlias + `.project_id, ` + recordAlias + `.id::text)
		AND audit.resource_type = 'work_item' AND ` + recordAlias + `.archived_at IS NULL AND ` + recordAlias + `.deleted_at IS NULL`
}

// AutomationStatusOriginSelectSQL builds the read-only LATERAL subquery reading
// the current status entry's automation origin.
func AutomationStatusOriginSelectSQL(recordAlias, condition string) string {
	return `SELECT ` + planActivityAuditAutomationCauseSQL + `, 0 AS node_attempt
		FROM audit_events audit WHERE (` + condition + `) AND ` + planActivityAuditRecordScopeSQL(recordAlias) + `
		AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = ` + recordAlias + `.status_entered_revision
		AND audit.details->>'status' = ` + recordAlias + `.status
		ORDER BY audit.id LIMIT 1`
}

// PlanActivityAutomationOriginSQL builds the read-only LATERAL join attributing
// a completed activity predecessor's automation origin.
func PlanActivityAutomationOriginSQL(nodeID, collect string) string {
	return `LEFT JOIN LATERAL (
		(` + AutomationStatusOriginSelectSQL("r", collect+` AND (`+nodeID+`) = ''`) + `)
		UNION ALL
		(SELECT ` + planActivityAuditAutomationCauseSQL + `, attempt.attempt AS node_attempt
		FROM record_node_attempts attempt JOIN audit_events audit ON ` + planActivityAuditRecordScopeSQL("r") + `
		WHERE (` + collect + `) AND (` + nodeID + `) <> ''
		AND (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) = (r.tenant_id, r.project_id, r.id, (` + nodeID + `))
		AND attempt.snapshot->>'state' = 'completed' AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND audit.event_type = 'work_item.node_completed' AND audit.resource_revision <= r.revision
		AND audit.details->>'workflowId' = r.flow_key AND audit.details->>'nodeId' = attempt.node_id
		AND audit.details->'attempt' = to_jsonb(attempt.attempt)
		ORDER BY audit.resource_revision DESC, audit.id LIMIT 1)
	) origin ON true`
}

// PlanActivityDoneSQL returns the read-only SQL predicate checking whether a
// record or workflow node activity is currently completed.
func PlanActivityDoneSQL(nodeID string) string {
	return `CASE WHEN r.deleted_at IS NOT NULL THEN false WHEN (` + nodeID + `) <> '' THEN EXISTS (
		SELECT 1 FROM record_node_attempts a WHERE (a.tenant_id, a.project_id, a.record_id, a.current_node_id)
			= (r.tenant_id, r.project_id, r.id, (` + nodeID + `)) AND a.snapshot->>'state' = 'completed'
	) ELSE EXISTS (
		SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE status_definition->>'id' = r.status AND status_definition->>'category' = 'done'
	) END`
}
