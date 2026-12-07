package store

import (
	"context"
	"database/sql"
	"errors"
	"iter"
	"maps"
	"slices"
	"time"

	"ones.local/backend/internal/authzsql"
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
	inherited                 completedRecordCause
}

// Inherited cause is attached by a checked completion command that has
// already persisted the triggering work item in this same transaction.
type completedRecordCause struct {
	tx                            *sql.Tx
	tenantID, projectID, recordID string
	cause                         automationCause
}

func (origin completedRecordCause) matches(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, records []string) bool {
	return tx != nil && origin.tx == tx && origin.tenantID != "" && origin.tenantID == actor.TenantID &&
		origin.projectID == projectID && origin.recordID != "" && len(records) == 1 && records[0] == origin.recordID &&
		crossSpaceStatusSystemActor(actor, origin.tenantID) && automationCauseFrom(ctx, tx, actor.TenantID) == origin.cause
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
	if evidence.inherited != (completedRecordCause{}) && !evidence.inherited.matches(ctx, tx, actor, projectID, recordIDs) {
		return nil, crossSpaceSyncWriteDenied()
	}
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
	system := Principal{TenantID: actor.TenantID}
	cause := evidence.inherited.cause
	if command := automationActionFrom(ctx, actor); command != nil && automationCommandMatchesProject(command, tx, actor, projectID) {
		cause = automationCause{ProjectID: projectID, RunID: command.RunID}
	}
	ctx = withAutomationCause(ctx, tx, actor.TenantID, cause)
	collectCause := evidence.collectPrerequisiteCauses
	// The project lock covers the published workflow and the current attempts.
	// Looking up possible targets does not grant project or work-item access.
	access := recordAccess{tx: tx, actor: system, projectID: projectID}
	changed := make(map[string]bool)
	for len(queue.pending) > 0 {
		seeds := slices.Collect(maps.Keys(queue.pending))
		clear(queue.pending)
		candidates, err := deliverableAutomaticNodeCandidates(ctx, queue, seeds)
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

func deliverableAutomaticNodeCandidates(ctx context.Context, queue *deliverableReconciliation, seeds []string) ([]string, error) {
	return queryRows(ctx, queue.tx, func(row scanner) (string, error) {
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
	ORDER BY r.id`, queue.tenantID, queue.projectID, seeds)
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
		command, err := authorizeDeliverableNodeCompletion(ctx, access, before, node, state.Attempts[index], collectCause)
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
		err = command.complete(ctx, access, before, flow, graph, state, current, collectCause)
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
			if !exists || !isDeliverableAutomaticAttempt(node, state.Attempts[index]) {
				continue
			}
			if !yield(node, index) {
				return
			}
		}
	}
}

func isDeliverableAutomaticAttempt(node ProjectWorkflowNode, attempt RecordNodeAttempt) bool {
	return node.ID != "" && node.ID == attempt.NodeID && attempt.Attempt > 0 &&
		attempt.State == nodeActive && attempt.InvalidatedAt == nil && !attempt.ArchivedByWorkflowMigration && len(attempt.Votes) == 0 &&
		node.Completion == automaticNodeCompletion && node.AutoCompleteOnDeliverables && node.PlanDeliverables != nil &&
		slices.ContainsFunc(node.PlanDeliverables.Generate, func(binding ProjectPlanDeliverableGeneration) bool { return binding.RequireCompletion })
}

// A published node definition can authorize one active attempt in its pinned
// workflow, even if the triggering actor cannot read the work item. The
// record revision changes when the pin or current attempt changes; the
// existing ledger write checks that revision again under the project lock.
type deliverableNodeCompletion struct {
	tx                                        *sql.Tx
	tenantID, projectID, recordID, workflowID string
	recordRevision                            int64
	attempt                                   recordNodeAttemptRef
	cause                                     automationCause
}

func authorizeDeliverableNodeCompletion(ctx context.Context, access recordAccess, before Record, node ProjectWorkflowNode,
	attempt RecordNodeAttempt, collectCause bool) (deliverableNodeCompletion, error) {
	if access.tx == nil || before.ID == "" || before.WorkflowID == "" || before.Revision < 1 ||
		!isDeliverableAutomaticAttempt(node, attempt) {
		return deliverableNodeCompletion{}, invalidDeliverableNodeCompletion()
	}
	cause, err := checkDeliverableAutomaticNode(ctx, access, before, node, attempt, collectCause)
	if err != nil {
		return deliverableNodeCompletion{}, err
	}
	return deliverableNodeCompletion{
		tx: access.tx, tenantID: access.actor.TenantID, projectID: access.projectID,
		recordID: before.ID, workflowID: before.WorkflowID, recordRevision: before.Revision,
		attempt: recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}, cause: cause,
	}, nil
}

func (command deliverableNodeCompletion) finish(access recordAccess, before Record, attempt *RecordNodeAttempt, outgoing []ProjectNodeEdge, now time.Time) error {
	if attempt == nil || command.tx == nil || command.tx != access.tx || command.tenantID != access.actor.TenantID ||
		command.projectID != access.projectID || command.recordID != before.ID || command.workflowID != before.WorkflowID ||
		command.recordRevision != before.Revision || command.attempt.NodeID != attempt.NodeID || command.attempt.Attempt != attempt.Attempt ||
		attempt.State != nodeActive || attempt.InvalidatedAt != nil || attempt.ArchivedByWorkflowMigration || len(attempt.Votes) != 0 {
		return invalidDeliverableNodeCompletion()
	}
	finishRecordNodeAttempt(attempt, outgoing, before.Values, now)
	return nil
}

func invalidDeliverableNodeCompletion() error {
	return conflict("node_attempt_conflict", "节点已进入别的流程版本或处理轮次")
}

func (command deliverableNodeCompletion) complete(ctx context.Context, access recordAccess, before Record, flow recordFlowSnapshot,
	graph recordNodeGraph, state recordNodeState, current map[string]int, collectCause bool) error {
	index, exists := current[command.attempt.NodeID]
	if !exists || index < 0 || index >= len(state.Attempts) {
		return invalidDeliverableNodeCompletion()
	}
	candidate := recordNodeState{Attempts: slices.Clone(state.Attempts)}
	candidateCurrent := maps.Clone(current)
	mutation := recordNodeMutation{record: before, openedFrom: len(candidate.Attempts), collectAutomationCause: collectCause}
	now := nodeActionTime()
	attempt := &candidate.Attempts[index]
	if err := command.finish(access, before, attempt, graph.outgoing[command.attempt.NodeID], now); err != nil {
		return err
	}
	mutation.captureCompletion(attempt, false)
	mutation.completionData["completionTrigger"] = "deliverables"
	if err := advanceRecordNodeStartsWithCauses(ctx, access.tx, command.tenantID, command.projectID, command.recordID,
		graph, &candidate, candidateCurrent, now, collectCause); err != nil {
		return err
	}
	mutation.record.Status = candidate.status(flow, candidateCurrent)
	cause, err := checkRecordNodeMutationFinish(ctx, access, before, mutation, true)
	if err != nil {
		return err
	}
	cause = mergeAutomationCause(mergeAutomationCause(automationCauseFrom(ctx, access.tx, command.tenantID), command.cause), cause)
	ctx = withAutomationCause(ctx, access.tx, command.tenantID, cause)
	audit := command.completionAudit(before, mutation, candidate.Attempts[mutation.openedFrom:])
	if err := command.persist(withDeliverableNodeAudit(ctx, audit), access, before, candidate, &mutation); err != nil {
		return err
	}
	ctx = withAutomationCause(ctx, access.tx, command.tenantID, mutation.automationCause)
	wake := withDeliverableNodeWakeAudit(ctx, command)
	return wakePlanNodeStartsForCompletedTask(wake, access.tx, access.actor, access.projectID, before, mutation.record,
		nodeStartEvidence{collectCause: collectCause})
}

// Only status and revision may change on the record itself. Field, attachment,
// assignee, and user-audience mutations stay on the ordinary command path.
func (command deliverableNodeCompletion) persist(ctx context.Context, access recordAccess, before Record,
	state recordNodeState, mutation *recordNodeMutation) error {
	err := command.tx.QueryRowContext(ctx, `UPDATE records r SET status=$4, revision=revision+1
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND (r.revision,r.flow_key)=($5,$6) AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)+` RETURNING r.revision`,
		command.tenantID, command.projectID, command.recordID, mutation.record.Status, command.recordRevision, command.workflowID).
		Scan(&mutation.record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return err
	}
	return persistRecordNodeLedgerAndEvents(ctx, access, before, state, mutation, nil)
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
