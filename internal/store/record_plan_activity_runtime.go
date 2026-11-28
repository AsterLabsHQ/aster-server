package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

const planActivityPredecessorVersionsSQL = `LEFT JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision)
		= (r.tenant_id, r.project_id, r.config_revision)
	LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`

const planActivityAuditAutomationCauseSQL = `COALESCE(audit.caused_by_automation_project_id, audit.project_id) AS project_id,
	COALESCE(audit.caused_by_automation_run_id, audit.actor_automation_run_id) AS run_id`

func planActivityAuditRecordScopeSQL(recordAlias string) string {
	return `(audit.tenant_id, audit.project_id, audit.resource_id) = (` + recordAlias + `.tenant_id, ` + recordAlias + `.project_id, ` + recordAlias + `.id::text)
		AND audit.resource_type = 'work_item' AND ` + recordAlias + `.archived_at IS NULL AND ` + recordAlias + `.deleted_at IS NULL`
}

// Read the audit of the current status entry. A record with no proven entry
// has no automation attribution, even if it has earlier automation events.
func automationStatusOriginSelectSQL(recordAlias, condition string) string {
	return `SELECT ` + planActivityAuditAutomationCauseSQL + `, 0 AS node_attempt
		FROM audit_events audit WHERE (` + condition + `) AND ` + planActivityAuditRecordScopeSQL(recordAlias) + `
		AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = ` + recordAlias + `.status_entered_revision
		AND audit.details->>'status' = ` + recordAlias + `.status
		ORDER BY audit.id LIMIT 1`
}

func planActivityAutomationOriginSQL(nodeID, collect string) string {
	return `LEFT JOIN LATERAL (
		(` + automationStatusOriginSelectSQL("r", collect+` AND (`+nodeID+`) = ''`) + `)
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

// A branch skip or a completed attempt invalidated by a return cannot fulfill an explicit dependency.
func planActivityDoneSQL(nodeID, defaultStatuses string) string {
	return `CASE WHEN r.deleted_at IS NOT NULL THEN false WHEN (` + nodeID + `) <> '' THEN EXISTS (
		SELECT 1 FROM record_node_attempts a WHERE (a.tenant_id, a.project_id, a.record_id, a.current_node_id)
			= (r.tenant_id, r.project_id, r.id, (` + nodeID + `)) AND a.snapshot->>'state' = 'completed'
	) ELSE EXISTS (
		SELECT 1 FROM jsonb_array_elements(` + pinnedRecordStatusesSQL(defaultStatuses) + `) AS status_definition
		WHERE status_definition->>'id' = r.status AND status_definition->>'category' = 'done'
	) END`
}

func planActivityRecordDone(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) (bool, error) {
	defaults, _ := json.Marshal(defaultWorkflow().Statuses)
	var done bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r `+planActivityPredecessorVersionsSQL+`
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND `+planActivityDoneSQL("$4::text", "$5")+`)`,
		tenantID, projectID, recordID, nodeID, string(defaults)).Scan(&done)
	return done, err
}

func validatePlanActivityPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish bool) error {
	_, err := checkPlanActivityPredecessors(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, false)
	return err
}

func checkPlanActivityPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string,
	checkStart, checkFinish, collectCause bool) (automationCause, error) {
	return checkPlanActivityPredecessorsWithLocalNodes(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, nil)
}

func checkPlanActivityPredecessorsWithLocalNodes(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string,
	checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (automationCause, error) {
	if !checkStart && !checkFinish {
		return automationCause{}, nil
	}
	type predecessor struct {
		kind  string
		done  bool
		cause automationCause
	}
	defaults, _ := json.Marshal(defaultWorkflow().Statuses)
	readiness := planActivityDoneSQL("d.predecessor_node_id", "$7")
	args := []any{tenantID, projectID, recordID, nodeID, checkStart, checkFinish, string(defaults), collectCause}
	if completedLocalNodes != nil {
		readiness = `CASE WHEN (d.predecessor_project_id, d.predecessor_record_id) = ($2, $3) AND d.predecessor_node_id <> ''
			THEN d.predecessor_node_id = ANY($9::text[]) ELSE ` + readiness + ` END`
		args = append(args, completedLocalNodes)
	}
	readiness = `(d.predecessor_project_id = $2 OR project_scope_is_active($1,d.predecessor_project_id)) AND (` + readiness + `)`
	predecessors, err := queryRows(ctx, tx, func(row scanner) (predecessor, error) {
		var entry predecessor
		err := row.Scan(&entry.kind, &entry.done, &entry.cause.ProjectID, &entry.cause.RunID)
		return entry, err
	}, `SELECT d.kind, readiness.done, COALESCE(origin.project_id, ''), COALESCE(origin.run_id, '')
		FROM (
			SELECT project_id AS predecessor_project_id, predecessor_record_id, predecessor_node_id, kind
			FROM record_plan_activity_dependencies
			WHERE (tenant_id, project_id, target_record_id, target_node_id) = ($1, $2, $3, $4)
			UNION ALL
			SELECT predecessor_project_id, predecessor_record_id, predecessor_node_id, kind
			FROM cross_project_plan_dependencies
			WHERE (tenant_id, target_project_id, target_record_id, target_node_id) = ($1, $2, $3, $4)
		) d LEFT JOIN records r
			ON (r.tenant_id, r.project_id, r.id) = ($1, d.predecessor_project_id, d.predecessor_record_id)
		`+planActivityPredecessorVersionsSQL+`
		CROSS JOIN LATERAL (SELECT `+readiness+` AS done) readiness
		`+planActivityAutomationOriginSQL("d.predecessor_node_id", "$8::boolean AND readiness.done")+`
		WHERE (($5 AND d.kind = 'finish_to_start') OR ($6 AND d.kind = 'finish_to_finish'))
		AND (NOT readiness.done OR origin.run_id IS NOT NULL)
		ORDER BY d.kind DESC LIMIT (CASE WHEN $8::boolean THEN NULL ELSE 1 END)`, args...)
	if err != nil {
		return automationCause{}, err
	}
	var cause automationCause
	for _, entry := range predecessors {
		if !entry.done {
			if entry.kind == taskDependencyFinishToStart {
				return automationCause{}, conflict("plan_activity_predecessors_incomplete_for_start", "前置活动完成后才能开始此任务")
			}
			return automationCause{}, conflict("plan_activity_predecessors_incomplete_for_finish", "前置活动完成后才能结束此活动")
		}
		cause = mergeAutomationCause(cause, entry.cause)
	}
	return cause, nil
}

func recordHasPlanNodeDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
	var linked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id, d.project_id, d.target_record_id) = ($1, $2, $3) AND d.target_node_id <> ''
		UNION ALL SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id, d.project_id, d.predecessor_record_id) = ($1, $2, $3) AND d.predecessor_node_id <> ''
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id, d.target_project_id, d.target_record_id) = ($1, $2, $3) AND d.target_node_id <> ''
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id, d.predecessor_project_id, d.predecessor_record_id) = ($1, $2, $3) AND d.predecessor_node_id <> '')`,
		tenantID, projectID, recordID).Scan(&linked)
	return linked, err
}

func enteredRecordDone(before, after Record) bool {
	return statusCategory(before.Workflow, before.Status) != "done" && statusCategory(after.Workflow, after.Status) == "done"
}

func wakePlanNodeStartsForCompletedTask(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, before, after Record, collectCause bool) error {
	if !enteredRecordDone(before, after) {
		return nil
	}
	_, err := wakePlanNodeStartsWithCauses(ctx, tx, actor, projectID, []string{after.ID}, collectCause)
	return err
}

func wakePlanNodeStarts(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, completedTaskIDs []string) ([]string, error) {
	return wakePlanNodeStartsWithCauses(ctx, tx, actor, projectID, completedTaskIDs, actor.crossProjectNodeStart)
}

// The caller holds the project lock and has saved the completion of every supplied task.
// Activation is a consequence of those completions and carries their actor without exposing dependency endpoints in the event.
func wakePlanNodeStartsWithCauses(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, completedTaskIDs []string, collectCause bool) ([]string, error) {
	if len(completedTaskIDs) == 0 {
		return nil, nil
	}
	owners, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT DISTINCT d.target_record_id FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id)=($1,$2) AND d.predecessor_record_id=ANY($3::uuid[])
		AND d.predecessor_node_id='' AND d.target_node_id<>'' AND d.kind='finish_to_start'
		ORDER BY d.target_record_id`, actor.TenantID, projectID, completedTaskIDs)
	if err != nil {
		return nil, err
	}
	for _, ownerID := range owners {
		if err := reconcileRecordNodeStartAttemptsWithCauses(ctx, tx, actor, projectID, ownerID, false, collectCause); err != nil {
			return nil, err
		}
	}
	return owners, nil
}
