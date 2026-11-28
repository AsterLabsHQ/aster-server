package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type crossSpaceFlowWork struct {
	relation CrossSpaceRelation
	rule     CrossSpaceFlowRule
}

func loadAuthorizedCrossSpaceFlow(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (crossSpaceFlowWork, string, error) {
	var work crossSpaceFlowWork
	relation, err := loadCrossSpaceRelation(ctx, tx, job.TenantID, job.RelationID, false)
	if crossSpaceSyncDomainStatus(err) == 404 || (err == nil && relation.State != crossSpaceRelationActive) {
		return work, "relation_unavailable", nil
	}
	if err != nil {
		return work, "", err
	}
	states, err := loadCrossSpaceFlowDirections(ctx, tx, job.TenantID, job.RelationID)
	if err != nil {
		return work, "", err
	}
	state := states[job.Direction]
	grant, ruleSet := state.Grant, state.Rule
	if !grant.Enabled || !ruleSet.Enabled || grant.Revision != job.GrantRevision ||
		ruleSet.Revision != job.RuleRevision || ruleSet.GrantRevision != grant.Revision {
		return work, "authorization_changed", nil
	}
	index := slices.IndexFunc(ruleSet.Rules, func(rule CrossSpaceFlowRule) bool { return rule.ID == job.WorkflowRuleID })
	if index < 0 {
		return work, "authorization_changed", nil
	}
	rule := ruleSet.Rules[index]
	if rule.Mode == CrossSpaceFlowPrerequisite && rule.Target.NodeID == "" {
		return work, "authorization_changed", nil
	}
	source, target := crossSpaceSyncEndpoints(relation, job.Direction)
	sourceCatalog, err := loadCrossSpaceFlowCatalog(ctx, tx, job.TenantID, source)
	if err != nil {
		return work, "", err
	}
	targetCatalog, err := loadCrossSpaceFlowCatalog(ctx, tx, job.TenantID, target)
	if err != nil {
		return work, "", err
	}
	if sourceCatalog.revision != job.SourceDefinitionRevision || targetCatalog.revision != job.TargetDefinitionRevision {
		return work, "definition_changed", nil
	}
	if !crossSpaceFlowRuleValid(rule, grant, sourceCatalog, targetCatalog) {
		return work, "definition_unavailable", nil
	}
	return crossSpaceFlowWork{relation: relation, rule: rule}, "", nil
}

func crossSpaceFlowPinnedDefinition(pinned *recordFlowSnapshot, workflowID string) SpaceWorkflow {
	if pinned == nil {
		return SpaceWorkflow{}
	}
	return SpaceWorkflow{ID: workflowID, Statuses: pinned.Statuses, Transitions: pinned.Transitions, NodeFlow: pinned.NodeFlow}
}

// The queue holds both project rows, the spaces, the job, and a shared relation
// lock. The worker rolls back any guarded failure before retaining a receipt.
func applyCrossSpaceFlowJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (status, code string, err error) {
	work, code, err := loadAuthorizedCrossSpaceFlow(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if code != "" {
		return crossSpaceSyncSkipped, code, nil
	}
	if work.rule.Target.NodeID != job.TargetNodeID || (job.TargetNodeID == "") != (job.TargetNodeAttempt == 0) {
		return crossSpaceSyncSkipped, "authorization_changed", nil
	}
	linked, err := crossSpaceSyncEdgeExists(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if !linked {
		return crossSpaceSyncSkipped, "link_unavailable", nil
	}
	sourceDefinition, targetDefinition := crossSpaceSyncEndpoints(work.relation, job.Direction)
	actor := Principal{TenantID: job.TenantID}
	sourceAccess := newCrossSpaceSyncAccess(tx, actor, job.SourceProjectID, false)
	source, err := loadCrossSpaceSyncRecord(ctx, sourceAccess, job.SourceRecordID, sourceDefinition, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	targetAccess := newCrossSpaceSyncAccess(tx, actor, job.TargetProjectID, true)
	target, err := loadCrossSpaceSyncRecord(ctx, targetAccess, job.TargetRecordID, targetDefinition, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	if source.projectRevision != job.SourceProjectRevision || target.projectRevision != job.TargetProjectRevision {
		return crossSpaceSyncSkipped, "definition_changed", nil
	}
	projectTarget := func(workflow SpaceWorkflow) CrossSpaceFlowWorkflow {
		if work.rule.Mode == CrossSpaceFlowPrerequisite {
			return projectCrossSpaceFlowPrerequisiteTarget(workflow)
		}
		return projectCrossSpaceFlowWorkflow(workflow, true)
	}
	if !crossSpaceFlowRuleSourceAllowed(work.rule, []CrossSpaceFlowWorkflow{projectCrossSpaceFlowWorkflow(source.workflow, false)}) ||
		!crossSpaceFlowTargetAllowed(work.rule.Target, []CrossSpaceFlowWorkflow{projectTarget(target.workflow)}) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	_, sourcePin, err := recordWorkflowMigrationOrigin(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID)
	if err != nil {
		return "", "", err
	}
	_, targetPin, err := recordWorkflowMigrationOrigin(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID)
	if err != nil {
		return "", "", err
	}
	if !crossSpaceFlowRuleSourceAllowed(work.rule, []CrossSpaceFlowWorkflow{
		projectCrossSpaceFlowWorkflow(crossSpaceFlowPinnedDefinition(sourcePin, source.link.flowKey), false),
	}) || !crossSpaceFlowTargetAllowed(work.rule.Target, []CrossSpaceFlowWorkflow{
		projectTarget(crossSpaceFlowPinnedDefinition(targetPin, target.link.flowKey)),
	}) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	deliverableWake := work.rule.Mode == CrossSpaceFlowPrerequisite && targetPin != nil && targetPin.NodeFlow != nil &&
		slices.ContainsFunc(targetPin.NodeFlow.Nodes, func(node SpaceWorkflowNode) bool {
			return node.ID == job.TargetNodeID && node.AutoCompleteOnDeliverables
		})
	// A prerequisite wake delegates no transition authority. The published
	// deliverable mode itself permits the system to recheck the exact attempt.
	if !deliverableWake {
		action, err := targetAccess.loadRecordActionAccess(ctx, target.link.ID)
		if err != nil {
			return "", "", err
		}
		allowed, err := action.allows(ctx, targetAccess, Record{ID: target.link.ID}, action.policy.Transition, false)
		if err != nil {
			return "", "", err
		}
		if !allowed {
			return crossSpaceSyncSkipped, "target_action_denied", nil
		}
	}
	var matches bool
	var cause automationCause
	if job.TargetEventID == "" {
		matches, cause, err = currentCrossSpaceFlowOrigin(ctx, tx, job, work.rule)
	} else if work.rule.Mode == CrossSpaceFlowPrerequisite && job.TargetNodeID != "" {
		matches, cause, err = currentCrossSpaceFlowTargetWake(ctx, tx, job, work.rule.Target)
	}
	if err != nil {
		return "", "", err
	}
	if !matches {
		if job.TargetEventID != "" {
			return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
		}
		return crossSpaceSyncSkipped, "source_process_superseded", nil
	}
	targetAccess.actor.automationCause = cause
	if job.TargetNodeID != "" {
		if deliverableWake {
			return wakeCrossSpaceDeliverableAutomaticNode(ctx, tx, job, actor)
		}
		return completeCrossSpaceFlowTarget(ctx, tx, job, work.rule.Target, targetAccess)
	}
	return transitionCrossSpaceFlowTarget(ctx, tx, job, work.rule.Target, target, targetAccess)
}

func wakeCrossSpaceDeliverableAutomaticNode(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, actor Principal) (string, string, error) {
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
		return "", "", err
	}
	if !current {
		return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
	}
	// A wake is a hint. Only the current attempt's successful prerequisites
	// establish the generated completion's provenance.
	actor.crossSpacePrerequisiteWake = true
	if _, err := reconcileDeliverableAutomaticNodes(ctx, tx, actor, job.TargetProjectID, job.TargetRecordID); err != nil {
		return "", "", err
	}
	var completed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)=($1,$2,$3,$4,$5)
			AND attempt.snapshot->>'state'='completed')`, job.TenantID, job.TargetProjectID, job.TargetRecordID,
		job.TargetNodeID, job.TargetNodeAttempt).Scan(&completed)
	if err != nil {
		return "", "", err
	}
	if completed {
		return crossSpaceSyncSucceeded, "applied", nil
	}
	return crossSpaceSyncSkipped, "unchanged", nil
}

func completeCrossSpaceFlowTarget(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, target CrossSpaceFlowTarget,
	access recordAccess) (status, code string, err error) {
	var migrated bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND resource_type='work_item'
		AND event_type='work_item.workflow_migrated' AND resource_revision>$4)`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision).Scan(&migrated)
	if err != nil {
		return "", "", err
	}
	if migrated {
		return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
	}
	access.actor.crossSpaceSync = &crossSpaceSyncAuthority{tx: tx, projectID: job.TargetProjectID, recordID: job.TargetRecordID,
		jobID: job.ID, nodeID: job.TargetNodeID, nodeAttempt: job.TargetNodeAttempt, nodeWorkflowID: target.WorkflowID}
	completed, err := completeCrossSpaceRecordNode(ctx, access, job.TargetRecordID)
	if err == nil {
		if !completed {
			return crossSpaceSyncSkipped, "unchanged", nil
		}
		return crossSpaceSyncSucceeded, "applied", nil
	}
	var domain *Error
	if !errors.As(err, &domain) {
		return "", "", err
	}
	switch domain.Code {
	case crossSpaceFlowPrerequisiteUnmetCode:
		return crossSpaceSyncSkipped, "prerequisite_unmet", nil
	case "node_attempt_conflict", "node_not_active":
		return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
	case "task_predecessors_incomplete", "task_predecessors_incomplete_for_finish",
		"plan_activity_predecessors_incomplete_for_start", "plan_activity_predecessors_incomplete_for_finish":
		return crossSpaceSyncSkipped, "target_node_dependency_blocked", nil
	}
	switch {
	case domain.Status == 403:
		return crossSpaceSyncSkipped, "target_action_denied", nil
	case domain.Status == 404:
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	case domain.Status >= 400 && domain.Status < 500:
		return crossSpaceSyncFailed, "target_node_rejected", nil
	default:
		return "", "", err
	}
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

func transitionCrossSpaceFlowTarget(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, transition CrossSpaceFlowTarget,
	target crossSpaceSyncRecord, access recordAccess) (status, code string, err error) {
	if target.link.Status == transition.ToStatusID {
		return crossSpaceSyncSkipped, "unchanged", nil
	}
	var unchanged bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)
		AND archived_at IS NULL AND deleted_at IS NULL AND status=$4 AND status_entered_revision <= $5)`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, transition.FromStatusID, job.TargetRevision).Scan(&unchanged)
	if err != nil {
		return "", "", err
	}
	if !unchanged {
		return crossSpaceSyncSkipped, "target_status_changed", nil
	}
	access.actor.crossSpaceSync = &crossSpaceSyncAuthority{tx: tx, projectID: job.TargetProjectID, recordID: job.TargetRecordID,
		jobID: job.ID, transitionFrom: transition.FromStatusID, transitionTo: transition.ToStatusID}
	update, err := normalizeRecordUpdate(access.actor, UpdateRecordInput{Revision: target.link.Revision,
		ExpectedConfigRevision: &target.projectRevision, Status: &transition.ToStatusID})
	if err != nil {
		return "", "", err
	}
	if _, err := updateRecordInTransaction(ctx, access, target.projectRevision, target.link.ID, update, false); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Code == crossSpaceFlowPrerequisiteUnmetCode {
			return crossSpaceSyncSkipped, "prerequisite_unmet", nil
		}
		switch status := crossSpaceSyncDomainStatus(err); {
		case status == 403:
			return crossSpaceSyncSkipped, "target_action_denied", nil
		case status == 404:
			return crossSpaceSyncSkipped, "endpoint_unavailable", nil
		case status >= 400 && status < 500:
			return crossSpaceSyncFailed, "target_transition_rejected", nil
		default:
			return "", "", err
		}
	}
	return crossSpaceSyncSucceeded, "applied", nil
}
