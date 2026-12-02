package store

import (
	"context"
	"database/sql"
	"errors"
	"iter"
	"maps"
	"slices"
)

const deliverableAutomaticNodeActorID = "plan-deliverable-auto-complete"

type deliverableReconciliationKey struct{}

type deliverableReconciliation struct {
	tx        *sql.Tx
	tenantID  string
	projectID string
	pending   map[string]bool
}

// This setting selects the causal evidence collected from current prerequisites.
type deliverableCauseEvidence struct {
	collectPrerequisiteCauses bool
}

// The caller holds this project's write lock. Use this after the triggering
// records and their generated bindings or node attempts have been persisted.
// Starts opened during a completion can add more seeds to the same transaction.
func reconcileDeliverableAutomaticNodes(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	recordIDs ...string) (map[string]bool, error) {
	return reconcileDeliverableNodesWithCauseEvidence(ctx, tx, actor, projectID, deliverableCauseEvidence{}, recordIDs...)
}

func reconcileDeliverableNodesWithCauseEvidence(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	evidence deliverableCauseEvidence, recordIDs ...string) (map[string]bool, error) {
	if len(recordIDs) == 0 {
		return nil, nil
	}
	outer, _ := ctx.Value(deliverableReconciliationKey{}).(*deliverableReconciliation)
	if outer != nil && outer.tx == tx && outer.tenantID == actor.TenantID && outer.projectID == projectID {
		for _, id := range recordIDs {
			outer.pending[id] = true
		}
		return nil, nil
	}
	queue := &deliverableReconciliation{tx: tx, tenantID: actor.TenantID, projectID: projectID, pending: make(map[string]bool, len(recordIDs))}
	for _, id := range recordIDs {
		queue.pending[id] = true
	}
	ctx = context.WithValue(ctx, deliverableReconciliationKey{}, queue)
	system := Principal{TenantID: actor.TenantID, RequestID: deliverableAutomaticNodeActorID, deliverableAutomaticNode: true}
	if actor.canInheritAutomationCause() {
		system.automationCause = actor.automationCause
	}
	if origin := actor.automation; origin != nil && origin.tx == tx && origin.projectID == projectID {
		system.automationCause = automationCause{ProjectID: projectID, RunID: origin.runID}
	}
	collectCause := actor.canInheritAutomationCause() || evidence.collectPrerequisiteCauses
	// Published definitions authorize this specific automatic action. The user
	// completing a deliverable need not be able to see its source work item.
	access := recordAccess{tx: tx, actor: system, projectID: projectID, admin: true, writing: true}
	changed := make(map[string]bool)
	for len(queue.pending) > 0 {
		seeds := slices.Collect(maps.Keys(queue.pending))
		clear(queue.pending)
		candidates, err := deliverableAutomaticNodeCandidates(ctx, access, seeds)
		if err != nil {
			return nil, err
		}
		for _, id := range candidates {
			completed, err := reconcileOneDeliverableNodeFlow(ctx, access, id, collectCause)
			if err != nil {
				return nil, err
			}
			if completed {
				changed[id] = true
				queue.pending[id] = true
			}
		}
	}
	return changed, nil
}

func deliverableAutomaticNodeCandidates(ctx context.Context, access recordAccess, seeds []string) ([]string, error) {
	return queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `WITH RECURSIVE generated(record_id) AS (
		SELECT id FROM records WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])
			AND archived_at IS NULL AND deleted_at IS NULL
		UNION
		SELECT g.deliverable_id FROM generated
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,generated.record_id)
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id)=($1,$2,r.id)
		WHERE g.binding_state='attached' AND r.archived_at IS NULL AND r.deleted_at IS NULL
			AND ((g.source_node_id='' AND g.source_config_revision=r.config_revision) OR
			(g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)=
				(r.flow_config_revision,r.flow_key,`+recordWorkflowEpochForRecordSQL+`)))
	), affected(id) AS (
		SELECT unnest($3::uuid[])
		UNION SELECT record_id FROM generated
		UNION SELECT r.id FROM generated
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,generated.record_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,g.source_id)
		WHERE g.binding_state='attached' AND ((g.source_node_id='' AND g.source_config_revision=r.config_revision) OR
			(g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)=
				(r.flow_config_revision,r.flow_key,`+recordWorkflowEpochForRecordSQL+`)))
		UNION SELECT receipt.source_record_id FROM record_review_issues receipt
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
		WHERE (receipt.tenant_id,receipt.project_id)=($1,$2) AND receipt.issue_record_id=ANY($3::uuid[])
			AND `+currentReviewIssueSourceSQL+`
		UNION SELECT target_record_id FROM record_plan_activity_dependencies
		WHERE (tenant_id,project_id)=($1,$2) AND predecessor_record_id=ANY($3::uuid[])
		UNION SELECT task_id FROM task_dependencies WHERE (tenant_id,project_id)=($1,$2) AND predecessor_id=ANY($3::uuid[])
	)
	SELECT r.id FROM affected JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,affected.id)
	JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)=
		(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	WHERE r.archived_at IS NULL AND r.deleted_at IS NULL AND f.snapshot#>'{nodeFlow,nodes}' @> '[{"autoCompleteOnDeliverables":true}]'::jsonb
	ORDER BY r.id`, access.actor.TenantID, access.projectID, seeds)
}

func reconcileOneDeliverableNodeFlow(ctx context.Context, access recordAccess, id string, collectCause bool) (bool, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, id)
	if err != nil {
		return false, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, id)
	if err != nil {
		return false, err
	}
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	definitions := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	current := state.currentAttempts()
	for node, index := range graph.deliverableCompletionCandidates(definitions, state, current) {
		cause, err := checkDeliverableAutomaticNode(ctx, access, before, node, state.Attempts[index], collectCause)
		if err != nil {
			if blockedDeliverableAutomaticCompletion(err) {
				continue
			}
			return false, err
		}
		// Persist the candidate ledger under a savepoint. A whole-task finish
		// dependency can refer to this very node and must see its candidate state.
		// A blocked candidate leaves the triggering evidence change intact.
		if _, err := tx.ExecContext(ctx, "SAVEPOINT deliverable_automatic_node"); err != nil {
			return false, err
		}
		candidate := recordNodeState{Attempts: slices.Clone(state.Attempts)}
		candidateCurrent := maps.Clone(current)
		mutation := recordNodeMutation{record: before, openedFrom: len(candidate.Attempts), collectAutomationCause: collectCause}
		now := nodeActionTime()
		attempt := &candidate.Attempts[index]
		attempt.finish(graph.outgoing[node.ID], before.Values, now)
		mutation.captureCompletion(attempt, false)
		mutation.completionData["completionTrigger"] = "deliverables"
		if err := advanceRecordNodeStartsWithCauses(ctx, tx, actor.TenantID, projectID, id, graph, &candidate, candidateCurrent, now, collectCause); err != nil {
			return false, err
		}
		candidateAccess := access
		candidateAccess.actor.automationCause = mergeAutomationCause(actor.automationCause, cause)
		err = commitRecordNodeMutation(ctx, candidateAccess, before, flow, candidate, candidateCurrent, &mutation, true)
		if err != nil {
			if !blockedDeliverableAutomaticCompletion(err) {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT deliverable_automatic_node"); err != nil {
				return false, err
			}
		}
		if _, releaseErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT deliverable_automatic_node"); releaseErr != nil {
			return false, releaseErr
		}
		if err == nil {
			return true, nil
		}
	}
	return false, nil
}

// Each successful completion changes the ledger and may make an earlier
// candidate ready. Callers restart from the pinned graph's first node after it.
func (graph recordNodeGraph) deliverableCompletionCandidates(definitions map[string]ProjectWorkflowNode,
	state recordNodeState, current map[string]int) iter.Seq2[ProjectWorkflowNode, int] {
	return func(yield func(ProjectWorkflowNode, int) bool) {
		for _, nodeID := range graph.ordered {
			index, exists := current[nodeID]
			node := definitions[nodeID]
			if !exists || state.Attempts[index].State != nodeActive || state.Attempts[index].ArchivedByWorkflowMigration || len(state.Attempts[index].Votes) != 0 ||
				node.Completion != automaticNodeCompletion || !node.AutoCompleteOnDeliverables || node.PlanDeliverables == nil ||
				!slices.ContainsFunc(node.PlanDeliverables.Generate, func(binding ProjectPlanDeliverableGeneration) bool { return binding.RequireCompletion }) {
				continue
			}
			if !yield(node, index) {
				return
			}
		}
	}
}

func checkDeliverableAutomaticNode(ctx context.Context, access recordAccess, before Record, node ProjectWorkflowNode,
	attempt RecordNodeAttempt, collectCause bool) (automationCause, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if err := access.requireReviewIssuesClosed(ctx, before.ID, node, attempt.Attempt); err != nil {
		return automationCause{}, err
	}
	proofCause, err := checkPlanDeliverablesCompleted(ctx, tx, actor.TenantID, projectID, before, node.ID, node.PlanDeliverables, nil, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	startCause, err := checkRecordNodeCompletionStart(ctx, access, before, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	finishCause, err := checkPlanActivityPredecessors(ctx, tx, actor.TenantID, projectID, before.ID, node.ID, false, true, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	spaceCause, err := checkCrossSpaceFlowPrerequisites(ctx, access, before.ID, CrossSpaceFlowTarget{NodeID: node.ID}, collectCause)
	if err != nil || !collectCause {
		return automationCause{}, err
	}
	activationCause, err := recordNodeActivationAutomationCause(ctx, tx, actor.TenantID, projectID, before, attempt)
	if err != nil {
		return automationCause{}, err
	}
	cause := mergeAutomationCause(mergeAutomationCause(startCause, finishCause), spaceCause)
	return mergeAutomationCause(mergeAutomationCause(cause, activationCause), proofCause), nil
}

func blockedDeliverableAutomaticCompletion(err error) bool {
	var domain *Error
	if !errors.As(err, &domain) {
		return false
	}
	switch domain.Code {
	case "plan_deliverable_incomplete", planDeliverableConclusionUnmetCode, "task_predecessors_incomplete", "task_predecessors_incomplete_for_finish",
		"plan_activity_predecessors_incomplete_for_start", "plan_activity_predecessors_incomplete_for_finish", crossSpaceFlowPrerequisiteUnmetCode,
		reviewIssuesOpenCode:
		return true
	default:
		return false
	}
}
