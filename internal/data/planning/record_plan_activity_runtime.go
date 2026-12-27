package planning

import (
	"context"
	"database/sql"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	planActivityAuditCauseSQL = `COALESCE(audit.caused_by_automation_project_id, audit.project_id) AS project_id,
	COALESCE(audit.caused_by_automation_run_id, audit.actor_automation_run_id) AS run_id`
	planActivityAuditScopeSQL = `(audit.tenant_id, audit.project_id, audit.resource_id) = (r.tenant_id, r.project_id, r.id::text)
		AND audit.resource_type = 'work_item' AND r.archived_at IS NULL AND r.deleted_at IS NULL`
	planActivityDoneParam4SQL = `CASE WHEN r.deleted_at IS NOT NULL THEN false WHEN r.terminated_at IS NOT NULL THEN true WHEN ($4::text) <> '' THEN EXISTS (
		SELECT 1 FROM record_node_attempts a WHERE (a.tenant_id, a.project_id, a.record_id, a.current_node_id)
			= (r.tenant_id, r.project_id, r.id, ($4::text)) AND a.snapshot->>'state' = 'completed'
	) ELSE EXISTS (
		SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE status_definition->>'id' = r.status AND status_definition->>'category' = 'done'
	) END`
	planActivityDoneEmptyNodeSQL = `CASE WHEN r.deleted_at IS NOT NULL THEN false WHEN r.terminated_at IS NOT NULL THEN true WHEN (''::text) <> '' THEN EXISTS (
		SELECT 1 FROM record_node_attempts a WHERE (a.tenant_id, a.project_id, a.record_id, a.current_node_id)
			= (r.tenant_id, r.project_id, r.id, (''::text)) AND a.snapshot->>'state' = 'completed'
	) ELSE EXISTS (
		SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE status_definition->>'id' = r.status AND status_definition->>'category' = 'done'
	) END`
	planActivityDonePredNodeSQL = `CASE WHEN r.deleted_at IS NOT NULL THEN false WHEN r.terminated_at IS NOT NULL THEN true WHEN (d.predecessor_node_id) <> '' THEN EXISTS (
		SELECT 1 FROM record_node_attempts a WHERE (a.tenant_id, a.project_id, a.record_id, a.current_node_id)
			= (r.tenant_id, r.project_id, r.id, (d.predecessor_node_id)) AND a.snapshot->>'state' = 'completed'
	) ELSE EXISTS (
		SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE status_definition->>'id' = r.status AND status_definition->>'category' = 'done'
	) END`
	planActivityStatusOriginTaskSQL = `SELECT ` + planActivityAuditCauseSQL + `, 0 AS node_attempt
		FROM audit_events audit WHERE ($6::boolean AND readiness.done) AND ` + planActivityAuditScopeSQL + `
		AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = r.status_entered_revision
		AND audit.details->>'status' = r.status
		ORDER BY audit.id LIMIT 1`
	planActivityOriginPredecessorSQL = `LEFT JOIN LATERAL (
		(SELECT ` + planActivityAuditCauseSQL + `, 0 AS node_attempt
		FROM audit_events audit WHERE ($7::boolean AND readiness.done AND (d.predecessor_node_id) = '') AND ` + planActivityAuditScopeSQL + `
		AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = r.status_entered_revision
		AND audit.details->>'status' = r.status
		ORDER BY audit.id LIMIT 1)
		UNION ALL
		(SELECT ` + planActivityAuditCauseSQL + `, attempt.attempt AS node_attempt
		FROM record_node_attempts attempt JOIN audit_events audit ON ` + planActivityAuditScopeSQL + `
		WHERE ($7::boolean AND readiness.done) AND (d.predecessor_node_id) <> ''
		AND (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) = (r.tenant_id, r.project_id, r.id, (d.predecessor_node_id))
		AND attempt.snapshot->>'state' = 'completed' AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND audit.event_type = 'work_item.node_completed' AND audit.resource_revision <= r.revision
		AND audit.details->>'workflowId' = r.flow_key AND audit.details->>'nodeId' = attempt.node_id
		AND audit.details->'attempt' = to_jsonb(attempt.attempt)
		ORDER BY audit.resource_revision DESC, audit.id LIMIT 1)
	) origin ON true`
	planActivityOriginAdvanceSQL = `LEFT JOIN LATERAL (
		(SELECT ` + planActivityAuditCauseSQL + `, 0 AS node_attempt
		FROM audit_events audit WHERE ($4::boolean AND (d.local_node_id = '' OR d.predecessor_record_id = $3) AND (d.predecessor_node_id) = '') AND ` + planActivityAuditScopeSQL + `
		AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = r.status_entered_revision
		AND audit.details->>'status' = r.status
		ORDER BY audit.id LIMIT 1)
		UNION ALL
		(SELECT ` + planActivityAuditCauseSQL + `, attempt.attempt AS node_attempt
		FROM record_node_attempts attempt JOIN audit_events audit ON ` + planActivityAuditScopeSQL + `
		WHERE ($4::boolean AND (d.local_node_id = '' OR d.predecessor_record_id = $3)) AND (d.predecessor_node_id) <> ''
		AND (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) = (r.tenant_id, r.project_id, r.id, (d.predecessor_node_id))
		AND attempt.snapshot->>'state' = 'completed' AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND audit.event_type = 'work_item.node_completed' AND audit.resource_revision <= r.revision
		AND audit.details->>'workflowId' = r.flow_key AND audit.details->>'nodeId' = attempt.node_id
		AND audit.details->'attempt' = to_jsonb(attempt.attempt)
		ORDER BY audit.resource_revision DESC, audit.id LIMIT 1)
	) origin ON true`
)

func planActivityRecordDone(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string) (bool, error) {
	var done bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r `+planningtx.PlanActivityPredecessorFlowSQL+`
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND `+planActivityDoneParam4SQL+`)`,
		tenantID, projectID, recordID, nodeID).Scan(&done)
	return done, err
}

func checkPlanActivityPredecessorsWithLocalNodes(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string,
	checkStart, checkFinish, collectCause bool, completedLocalNodes []string,
) (automationmodel.Cause, error) {
	if !checkStart && !checkFinish {
		return automationmodel.Cause{}, nil
	}
	type predecessor struct {
		kind  string
		done  bool
		cause automationmodel.Cause
	}
	var rows *sql.Rows
	var err error
	if completedLocalNodes != nil {
		rows, err = tx.QueryContext(ctx, `SELECT d.kind, readiness.done, COALESCE(origin.project_id, ''), COALESCE(origin.run_id, '')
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
		`+planningtx.PlanActivityPredecessorFlowSQL+`
		CROSS JOIN LATERAL (SELECT (d.predecessor_project_id = $2 OR project_scope_is_active($1,d.predecessor_project_id)) AND (CASE WHEN (d.predecessor_project_id, d.predecessor_record_id) = ($2, $3) AND d.predecessor_node_id <> ''
			THEN d.predecessor_node_id = ANY($8::text[]) ELSE `+planActivityDonePredNodeSQL+` END) AS done) readiness
		`+planActivityOriginPredecessorSQL+`
		WHERE (($5 AND d.kind = 'finish_to_start') OR ($6 AND d.kind = 'finish_to_finish'))
		AND (NOT readiness.done OR origin.run_id IS NOT NULL)
		ORDER BY d.kind DESC LIMIT (CASE WHEN $7::boolean THEN NULL ELSE 1 END)`,
			tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, completedLocalNodes)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT d.kind, readiness.done, COALESCE(origin.project_id, ''), COALESCE(origin.run_id, '')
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
		`+planningtx.PlanActivityPredecessorFlowSQL+`
		CROSS JOIN LATERAL (SELECT (d.predecessor_project_id = $2 OR project_scope_is_active($1,d.predecessor_project_id)) AND (`+planActivityDonePredNodeSQL+`) AS done) readiness
		`+planActivityOriginPredecessorSQL+`
		WHERE (($5 AND d.kind = 'finish_to_start') OR ($6 AND d.kind = 'finish_to_finish'))
		AND (NOT readiness.done OR origin.run_id IS NOT NULL)
		ORDER BY d.kind DESC LIMIT (CASE WHEN $7::boolean THEN NULL ELSE 1 END)`,
			tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause)
	}
	predecessors, err := scanRows(rows, err, func(row scanner) (predecessor, error) {
		var entry predecessor
		err := row.Scan(&entry.kind, &entry.done, &entry.cause.ProjectID, &entry.cause.RunID)
		return entry, err
	})
	if err != nil {
		return automationmodel.Cause{}, err
	}
	var cause automationmodel.Cause
	for _, entry := range predecessors {
		if !entry.done {
			return automationmodel.Cause{}, incompleteActivityDependency(entry.kind)
		}
		cause = automationmodel.MergeCause(cause, entry.cause)
	}
	return cause, nil
}

func incompleteActivityDependency(kind string) error {
	if kind == taskDependencyFinishToStart {
		return conflict("plan_activity_predecessors_incomplete_for_start", "前置活动完成后才能开始此任务")
	}
	return conflict("plan_activity_predecessors_incomplete_for_finish", "前置活动完成后才能结束此活动")
}

func transitionChecks(beforeCategory, afterCategory string) (bool, bool) {
	return beforeCategory == "todo" && afterCategory != "todo", beforeCategory != "done" && afterCategory == "done"
}

func checkRecordTransitionPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string,
	beforeCategory, afterCategory string, collectCause bool,
) (automationmodel.Cause, error) {
	checkStart, checkFinish := transitionChecks(beforeCategory, afterCategory)
	taskCause, err := checkTaskPredecessors(ctx, tx, tenantID, projectID, recordID, predecessorIDs, checkStart, checkFinish, collectCause)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	activityCause, err := checkPlanActivityPredecessorsWithLocalNodes(ctx, tx, tenantID, projectID, recordID, "", checkStart, checkFinish, collectCause, nil)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	return automationmodel.MergeCause(taskCause, activityCause), nil
}

func checkTaskPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, predecessorIDs []string,
	checkStart, checkFinish, collectCause bool,
) (automationmodel.Cause, error) {
	if len(predecessorIDs) == 0 || (!checkStart && !checkFinish) {
		return automationmodel.Cause{}, nil
	}
	type predecessor struct {
		kind  string
		found bool
		done  bool
		cause automationmodel.Cause
	}
	rows, err := tx.QueryContext(ctx, `SELECT dependency.kind, r.id IS NOT NULL AND flow.snapshot IS NOT NULL, readiness.done,
		COALESCE(origin.project_id, ''), COALESCE(origin.run_id, '')
		FROM task_dependencies dependency LEFT JOIN records r
		ON (r.tenant_id,r.project_id,r.id)=(dependency.tenant_id,dependency.project_id,dependency.predecessor_id)
		`+planningtx.PlanActivityPredecessorFlowSQL+`
		CROSS JOIN LATERAL (SELECT `+planActivityDoneEmptyNodeSQL+` AS done) readiness
		LEFT JOIN LATERAL (`+planActivityStatusOriginTaskSQL+`) origin ON true
		WHERE (dependency.tenant_id,dependency.project_id,dependency.task_id)=($1,$2,$3)
		AND (($4 AND dependency.kind='finish_to_start') OR ($5 AND dependency.kind='finish_to_finish'))
		ORDER BY dependency.predecessor_id`, tenantID, projectID, recordID, checkStart, checkFinish, collectCause)
	dependencies, err := scanRows(rows, err, func(row scanner) (predecessor, error) {
		var entry predecessor
		err := row.Scan(&entry.kind, &entry.found, &entry.done, &entry.cause.ProjectID, &entry.cause.RunID)
		return entry, err
	})
	if err != nil {
		return automationmodel.Cause{}, err
	}
	var cause automationmodel.Cause
	for _, dependency := range dependencies {
		if !dependency.found {
			return automationmodel.Cause{}, invisibleRecord()
		}
		if !dependency.done {
			return automationmodel.Cause{}, incompleteTaskDependency(dependency.kind)
		}
		cause = automationmodel.MergeCause(cause, dependency.cause)
	}
	return cause, nil
}

func incompleteTaskDependency(kind string) error {
	if kind == taskDependencyFinishToFinish {
		return conflict("task_predecessors_incomplete_for_finish", "前置任务完成后才能完成此任务")
	}
	return conflict("task_predecessors_incomplete", "前置任务完成后才能开始此任务")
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

func listCompletedTaskPlanNodeWakeOwners(ctx context.Context, tx *sql.Tx, tenantID, projectID string, completedTaskIDs []string) ([]string, error) {
	if len(completedTaskIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT d.target_record_id FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id)=($1,$2) AND d.predecessor_record_id=ANY($3::uuid[])
		AND d.predecessor_node_id='' AND d.target_node_id<>'' AND d.kind='finish_to_start'
		ORDER BY d.target_record_id`, tenantID, projectID, completedTaskIDs)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

type startDependency struct {
	targetNodeID  string
	localNodeID   string
	done          bool
	originAttempt int
	cause         automationmodel.Cause
}

func advanceRecordNodeStartsWithCauses(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	graph workitemmodel.RecordNodeGraph, state *workitemmodel.RecordNodeState, current map[string]int, now time.Time, collectCause bool,
) error {
	rows, err := tx.QueryContext(ctx, `SELECT d.target_node_id, d.local_node_id, CASE WHEN d.local_node_id = ''
		THEN (d.predecessor_project_id = $2 OR project_scope_is_active($1,d.predecessor_project_id))
			AND (`+planActivityDonePredNodeSQL+`) ELSE false END,
		COALESCE(origin.node_attempt, 0), COALESCE(origin.project_id, ''), COALESCE(origin.run_id, '')
		FROM (
			SELECT target_node_id, project_id AS predecessor_project_id, predecessor_record_id,
				predecessor_node_id, predecessor_node_id AS local_node_id
			FROM record_plan_activity_dependencies
			WHERE (tenant_id, project_id, target_record_id) = ($1, $2, $3)
				AND target_node_id <> '' AND kind = 'finish_to_start'
			UNION ALL
			SELECT target_node_id, predecessor_project_id, predecessor_record_id, predecessor_node_id, ''
			FROM cross_project_plan_dependencies
			WHERE (tenant_id, target_project_id, target_record_id) = ($1, $2, $3)
				AND target_node_id <> '' AND kind = 'finish_to_start'
		) d JOIN records r
		ON (r.tenant_id, r.project_id, r.id) = ($1, d.predecessor_project_id, d.predecessor_record_id)
		`+planningtx.PlanActivityPredecessorFlowSQL+`
		`+planActivityOriginAdvanceSQL,
		tenantID, projectID, recordID, collectCause)
	dependencies, err := scanRows(rows, err, func(row scanner) (startDependency, error) {
		var edge startDependency
		err := row.Scan(&edge.targetNodeID, &edge.localNodeID, &edge.done, &edge.originAttempt, &edge.cause.ProjectID, &edge.cause.RunID)
		return edge, err
	})
	if err != nil {
		return err
	}
	advanceNodeStarts(graph, state, current, now, dependencies)
	return nil
}

func advanceNodeStarts(graph workitemmodel.RecordNodeGraph, state *workitemmodel.RecordNodeState, current map[string]int, now time.Time, dependencies []startDependency) {
	blocked := make(map[string]bool)
	var causes map[string]automationmodel.Cause
	for _, edge := range dependencies {
		done := edge.done
		if edge.localNodeID != "" {
			index, exists := current[edge.localNodeID]
			done = exists && state.Attempts[index].State == workitemmodel.NodeCompleted
			if !done || state.Attempts[index].ArchivedByWorkflowMigration || state.Attempts[index].Attempt != edge.originAttempt {
				edge.cause = automationmodel.Cause{}
			}
		}
		if !done {
			blocked[edge.targetNodeID] = true
		} else if edge.cause.RunID != "" {
			if causes == nil {
				causes = make(map[string]automationmodel.Cause)
			}
			causes[edge.targetNodeID] = automationmodel.MergeCause(causes[edge.targetNodeID], edge.cause)
		}
	}
	openedFrom := len(state.Attempts)
	graph.AdvanceWithStartGate(state, current, now, blocked)
	if len(causes) != 0 {
		for i := openedFrom; i < len(state.Attempts); i++ {
			attempt := &state.Attempts[i]
			if attempt.State == workitemmodel.NodeActive {
				attempt.AutomationCause = causes[attempt.NodeID]
			}
		}
	}
}

func reconcileRecordNodeStartAttempts(ctx context.Context, access planAccess, recordID string, reuseRevision bool) error {
	record, err := findRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return err
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, state, err := reader.LoadRequiredRecordNodeFlowTx(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return err
	}
	current := state.CurrentAttempts()
	if len(workitemmodel.RecordNodeWaitingForStart(flow, state, current)) == 0 {
		return nil
	}
	openedFrom := len(state.Attempts)
	graph := workitemmodel.CompileRecordNodeGraph(*flow.NodeFlow)
	if err := advanceRecordNodeStartsWithCauses(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, graph, &state, current, workitemmodel.NodeActionTime(), false); err != nil {
		return err
	}
	if openedFrom == len(state.Attempts) {
		return nil
	}
	if !reuseRevision {
		if err := bumpPlanDependencyRevision(ctx, access, &record); err != nil {
			return err
		}
	}
	if err := reader.SaveRecordNodeStateTx(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID, state); err != nil {
		return err
	}
	activated := state.Attempts[openedFrom:]
	ctx = workitemtx.BindDeliverableWakeActivationAudit(ctx, access.tx, access.actor.TenantID(), access.actor.MemberID(), access.actor.IsApplication(), access.projectID, record, activated)
	for _, attempt := range activated {
		if attempt.State != workitemmodel.NodeActive {
			continue
		}
		cause := attempt.AutomationCause
		if workitemtx.DeliverableNodeActivationInheritsCause(ctx, access.tx, access.actor.TenantID(), access.actor.MemberID(), access.actor.IsApplication(), access.projectID, record, attempt) {
			cause = automationmodel.MergeCause(automationtx.CauseFrom(ctx, access.tx, access.actor.TenantID()), cause)
		}
		eventCtx := automationtx.WithCause(ctx, access.tx, access.actor.TenantID(), cause)
		if err := access.appendRecordEvent(eventCtx, record, "work_item.node_activated", map[string]any{
			"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": record.WorkflowID,
		}); err != nil {
			return err
		}
	}
	return nil
}
