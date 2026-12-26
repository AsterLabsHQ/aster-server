package review

// A record can leave and later return to the same published workflow. The
// migration revision prevents a prior visit's ledger from becoming current again.
const RecordWorkflowEpochForRecordSQL = `COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration
	WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
	ORDER BY migration.record_revision DESC LIMIT 1),0)`

// CurrentReviewIssueSourceSQL matches a review issue receipt's gate epoch to the source record alias r.
const CurrentReviewIssueSourceSQL = `receipt.gate_workflow_epoch=` + RecordWorkflowEpochForRecordSQL

// ReviewIssueClosedSQL matches a closed issue record alias issue using its own pinned workflow snapshot.
const ReviewIssueClosedSQL = `(issue.deleted_at IS NOT NULL OR issue.archived_at IS NOT NULL OR issue.terminated_at IS NOT NULL OR EXISTS (
	SELECT 1 FROM project_record_flows issue_flow
	CROSS JOIN LATERAL jsonb_array_elements(issue_flow.snapshot->'statuses') status(definition)
	WHERE (issue_flow.tenant_id,issue_flow.project_id,issue_flow.config_revision,issue_flow.type_id,issue_flow.flow_key)
		=(issue.tenant_id,issue.project_id,issue.flow_config_revision,issue.type_id,issue.flow_key)
		AND status.definition->>'id'=issue.status AND status.definition->>'category'='done'
))`
