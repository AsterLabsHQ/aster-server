package store

import (
	"context"
	"database/sql"
	"errors"
)

func crossSpaceFlowPinnedDefinition(pinned *recordFlowSnapshot, workflowID string) ProjectWorkflow {
	if pinned == nil {
		return ProjectWorkflow{}
	}
	return ProjectWorkflow{ID: workflowID, Statuses: pinned.Statuses, Transitions: pinned.Transitions, NodeFlow: pinned.NodeFlow}
}

func crossSpaceAuditAutomationCauseSQL(alias string) string {
	return `COALESCE(` + alias + `.caused_by_automation_project_id,
		CASE WHEN ` + alias + `.actor_automation_run_id IS NOT NULL THEN ` + alias + `.project_id END, ''),
		COALESCE(` + alias + `.caused_by_automation_run_id, ` + alias + `.actor_automation_run_id, '')`
}

func scanCrossSpaceAuditAutomationCause(row scanner) (bool, automationCause, error) {
	var cause automationCause
	err := row.Scan(&cause.ProjectID, &cause.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, automationCause{}, nil
	}
	return err == nil, cause, err
}

func currentCrossSpaceFlowOrigin(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, rule CrossSpaceFlowRule) (bool, automationCause, error) {
	audit := `SELECT ` + crossSpaceAuditAutomationCauseSQL("origin") + ` FROM audit_events origin
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		WHERE (origin.tenant_id,origin.project_id,origin.resource_id,origin.id)=(r.tenant_id,r.project_id,r.id::text,$4)
		AND origin.resource_type='work_item' AND origin.resource_revision=$5
		AND (
			((origin.actor_member_id IS NOT NULL OR origin.actor_application_id IS NOT NULL)
				AND origin.actor_automation_run_id IS NULL AND origin.actor_cross_space_sync_job_id IS NULL)
			OR ($9 AND (
				origin.actor_cross_space_sync_job_id IS NOT NULL OR origin.actor_automation_run_id IS NOT NULL
				OR (((origin.event_type='work_item.node_activated' AND origin.request_id=$10) OR origin.request_id=$11)
					AND origin.actor_member_id IS NULL AND origin.actor_application_id IS NULL
					AND origin.actor_installation_id IS NULL))))
		AND r.archived_at IS NULL AND r.deleted_at IS NULL AND r.revision >= $5 AND r.flow_key=$6 `
	source := rule.Source
	allowInternalWake := rule.Mode == CrossSpaceFlowPrerequisite && job.TargetNodeID != ""
	if source.Kind == CrossSpaceFlowStatusTransition {
		return scanCrossSpaceAuditAutomationCause(tx.QueryRowContext(ctx, audit+`AND origin.event_type='work_item.status_changed'
			AND origin.details->>'previousStatus'=$7 AND origin.details->>'status'=$8
			AND r.status=$8 AND r.status_entered_revision=$5`,
			job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID, job.SourceRevision,
			source.WorkflowID, source.FromStatusID, source.ToStatusID, allowInternalWake, crossProjectNodeStartActorID, deliverableAutomaticNodeActorID))
	}
	eventType := "work_item.node_completed"
	if source.Kind == CrossSpaceFlowNodeActivated {
		eventType = "work_item.node_activated"
	}
	// Keep an activation valid after ordinary completion of that very attempt.
	// Returns and replacements invalidate it, and a new pinned workflow epoch
	// cannot lend a later record generation to an old node event.
	return scanCrossSpaceAuditAutomationCause(tx.QueryRowContext(ctx, audit+`AND origin.event_type=$7
		AND origin.details->>'workflowId'=$6 AND origin.details->>'nodeId'=$8
		AND EXISTS (SELECT 1 FROM record_node_attempts attempt
			WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)=($1,$2,$3,$8)
			AND to_jsonb(attempt.attempt)=origin.details->'attempt'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND (attempt.snapshot->>'state'='completed' OR ($7='work_item.node_activated' AND attempt.snapshot->>'state'='active')))
		AND NOT EXISTS (SELECT 1 FROM audit_events newer
			WHERE (newer.tenant_id,newer.project_id,newer.resource_id)=(r.tenant_id,r.project_id,r.id::text) AND newer.resource_type='work_item'
			AND newer.event_type='work_item.workflow_migrated' AND newer.resource_revision>$5)`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID, job.SourceRevision,
		source.WorkflowID, eventType, source.NodeID, allowInternalWake, crossProjectNodeStartActorID, deliverableAutomaticNodeActorID))
}

func currentCrossSpaceFlowTargetWake(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, target CrossSpaceFlowTarget) (bool, automationCause, error) {
	return scanCrossSpaceAuditAutomationCause(tx.QueryRowContext(ctx, `SELECT `+crossSpaceAuditAutomationCauseSQL("trigger")+` FROM audit_events trigger
		WHERE (trigger.tenant_id,trigger.project_id,trigger.id)=($1,$2,$3)
		AND ((trigger.resource_type='work_item'
			AND trigger.resource_id=$4 AND trigger.resource_revision=$5
			AND trigger.details->>'workflowId'=$6 AND (trigger.event_type='work_item.workflow_migrated'
				OR (trigger.event_type='work_item.node_activated'
					AND (trigger.details->>'nodeId',trigger.details->'attempt')=($7,to_jsonb($8::integer)))))
		OR (trigger.resource_type='cross_space_link' AND trigger.event_type IN ('work_item.cross_space_linked','work_item.cross_space_unlinked')
			AND (($9='source_to_target' AND (trigger.details->>'targetProjectId',trigger.details->>'targetRecordId')=($2,$4))
				OR ($9='target_to_source' AND (trigger.details->>'sourceProjectId',trigger.details->>'sourceRecordId')=($2,$4))))
		OR (trigger.resource_type='work_item'
			AND trigger.event_type IN ('work_item.status_changed','work_item.workflow_migrated','work_item.archived','`+recordDeletedEvent+`')
			AND EXISTS (SELECT 1 FROM record_review_issues receipt
				JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
				JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
				WHERE (receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
					=(trigger.tenant_id,trigger.project_id,parse_work_item_uuid(trigger.resource_id))
				AND receipt.source_record_id::text=$4 AND r.flow_key=$6 AND receipt.gate_node_id=$7
				AND receipt.gate_from_attempt<=$8 AND `+currentReviewIssueSourceSQL+` AND `+reviewIssueClosedSQL+`)))`,
		job.TenantID, job.TargetProjectID, job.TargetEventID, job.TargetRecordID, job.TargetRevision,
		target.WorkflowID, job.TargetNodeID, job.TargetNodeAttempt, job.Direction))
}

func evaluateCrossSpaceDeliverableWake(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (bool, bool, error) {
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=($1,$2,$3,$4,$5)
			AND attempt.snapshot->>'state'='active'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND NOT EXISTS (SELECT 1 FROM audit_events migrated
				WHERE (migrated.tenant_id,migrated.project_id,migrated.resource_id)=
					(attempt.tenant_id,attempt.project_id,attempt.record_id::text)
					AND migrated.resource_type='work_item' AND migrated.event_type='work_item.workflow_migrated'
					AND migrated.resource_revision>$6))`, job.TenantID, job.TargetProjectID, job.TargetRecordID,
		job.TargetNodeID, job.TargetNodeAttempt, job.TargetRevision).Scan(&current)
	if err != nil {
		return false, false, err
	}
	if !current {
		return false, false, nil
	}
	// A wake is a hint. Only the current attempt's successful prerequisites
	// establish the generated completion's provenance.
	evidence := deliverableCauseEvidence{collectPrerequisiteCauses: true}
	if _, err := reconcileDeliverableNodesWithCauseEvidence(ctx, tx, Principal{TenantID: job.TenantID}, job.TargetProjectID, evidence, job.TargetRecordID); err != nil {
		return false, false, err
	}
	var completed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=($1,$2,$3,$4,$5)
			AND attempt.snapshot->>'state'='completed')`, job.TenantID, job.TargetProjectID, job.TargetRecordID,
		job.TargetNodeID, job.TargetNodeAttempt).Scan(&completed)
	return current, completed, err
}
