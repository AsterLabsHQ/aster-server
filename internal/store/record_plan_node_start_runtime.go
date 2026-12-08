package store

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/workitemkit"
)

func advanceRecordNodeStartsWithCauses(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, graph recordNodeGraph,
	state *recordNodeState, current map[string]int, now time.Time, collectCause bool) error {
	type dependency struct {
		targetNodeID  string
		localNodeID   string
		done          bool
		originAttempt int
		cause         automationCause
	}
	dependencies, err := queryRows(ctx, tx, func(row scanner) (dependency, error) {
		var edge dependency
		err := row.Scan(&edge.targetNodeID, &edge.localNodeID, &edge.done, &edge.originAttempt, &edge.cause.ProjectID, &edge.cause.RunID)
		return edge, err
	}, `SELECT d.target_node_id, d.local_node_id, CASE WHEN d.local_node_id = ''
		THEN (d.predecessor_project_id = $2 OR project_scope_is_active($1,d.predecessor_project_id))
			AND (`+planActivityDoneSQL("d.predecessor_node_id")+`) ELSE false END,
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
		`+planActivityPredecessorFlowSQL+`
		`+planActivityAutomationOriginSQL("d.predecessor_node_id", "$4::boolean AND (d.local_node_id = '' OR d.predecessor_record_id = $3)"),
		tenantID, projectID, recordID, collectCause)
	if err != nil {
		return err
	}
	blocked := make(map[string]bool)
	var causes map[string]automationCause
	for _, edge := range dependencies {
		done := edge.done
		if edge.localNodeID != "" {
			// A same-workflow confirmation can satisfy this edge in the current
			// mutation, and a return can invalidate it before the ledger is saved.
			index, exists := current[edge.localNodeID]
			done = exists && state.Attempts[index].State == nodeCompleted
			if !done || state.Attempts[index].ArchivedByWorkflowMigration || state.Attempts[index].Attempt != edge.originAttempt {
				edge.cause = automationCause{}
			}
		}
		if !done {
			blocked[edge.targetNodeID] = true
		} else if edge.cause.RunID != "" {
			if causes == nil {
				causes = make(map[string]automationCause)
			}
			causes[edge.targetNodeID] = mergeAutomationCause(causes[edge.targetNodeID], edge.cause)
		}
	}
	openedFrom := len(state.Attempts)
	graph.AdvanceWithStartGate(state, current, now, blocked)
	if len(causes) != 0 {
		for i := openedFrom; i < len(state.Attempts); i++ {
			attempt := &state.Attempts[i]
			if attempt.State == nodeActive {
				attempt.AutomationCause = causes[attempt.NodeID]
			}
		}
	}
	return nil
}

// A dependency edit already advances the target revision. A prerequisite
// completing elsewhere advances it only if it actually opens a node round.
// Both calls hold the project write lock and emit activation in the same transaction.
func reconcileRecordNodeStartAttempts(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string, reuseRevision bool) error {
	return reconcileRecordNodeStartAttemptsWithCauses(ctx, tx, actor, projectID, recordID, reuseRevision, false, nil)
}

func reconcileRecordNodeStartAttemptsWithCauses(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string,
	reuseRevision, collectCause bool, command *nodeStartReconciliation) error {
	record, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return err
	}
	current := state.CurrentAttempts()
	if len(recordNodeWaitingForStart(flow, state, current)) == 0 {
		return nil
	}
	openedFrom := len(state.Attempts)
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	if err := advanceRecordNodeStartsWithCauses(ctx, tx, actor.TenantID, projectID, recordID, graph, &state, current, nodeActionTime(), collectCause); err != nil {
		return err
	}
	if openedFrom == len(state.Attempts) {
		return nil
	}
	if !reuseRevision {
		if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, &record); err != nil {
			return err
		}
	}
	if err := saveRecordNodeState(ctx, tx, actor.TenantID, projectID, record.ID, state); err != nil {
		return err
	}
	if command != nil {
		return command.appendActivations(ctx, record, state.Attempts[openedFrom:])
	}
	activated := state.Attempts[openedFrom:]
	ctx = workitemkit.BindDeliverableWakeActivationAudit(ctx, tx, actor.TenantID, actor.MemberID, actor.IsApplication(), projectID, workItemRecordFrom(record), activated)
	return appendRecordNodeStarts(ctx, tx, actor, projectID, record, activated)
}

func appendRecordNodeActivated(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, attempt RecordNodeAttempt) error {
	cause := attempt.AutomationCause
	if workitemkit.DeliverableNodeActivationInheritsCause(ctx, tx, actor.TenantID, actor.MemberID, actor.IsApplication(), projectID, workItemRecordFrom(record), attempt) {
		cause = mergeAutomationCause(automationCauseFrom(ctx, tx, actor.TenantID), cause)
	}
	ctx = withAutomationCause(ctx, tx, actor.TenantID, cause)
	return appendEvent(ctx, tx, actor, projectID, "work_item.node_activated", recordResource(record), map[string]any{
		"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": record.WorkflowID,
	})
}

func appendRecordNodeStarts(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, attempts []RecordNodeAttempt) error {
	for _, attempt := range attempts {
		if attempt.State == nodeActive {
			if err := appendRecordNodeActivated(ctx, tx, actor, projectID, record, attempt); err != nil {
				return err
			}
		}
	}
	return nil
}
