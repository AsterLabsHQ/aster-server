package workitem

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type deliverableReconciliationKey struct{}

type deliverableReconciliation struct {
	tx        *sql.Tx
	tenantID  string
	projectID string
	pending   map[string]bool
}

type deliverableCauseEvidence struct {
	collectPrerequisiteCauses bool
	inherited                 completedRecordCause
}

type completedRecordCause struct {
	tx                            *sql.Tx
	tenantID, projectID, recordID string
	cause                         automationmodel.Cause
}

func (origin completedRecordCause) matches(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, records []string) bool {
	return tx != nil && origin.tx == tx && origin.tenantID != "" && origin.tenantID == actor.TenantID() &&
		origin.projectID == projectID && origin.recordID != "" && len(records) == 1 && records[0] == origin.recordID &&
		actor.IsSystem() && actor.SystemTenantID == origin.tenantID && automationtx.CauseFrom(ctx, tx, actor.TenantID()) == origin.cause
}

func (s *Service) reconcileDeliverableAutomaticNodes(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string,
	recordIDs ...string,
) (map[string]bool, error) {
	return s.reconcileDeliverableNodesWithCauseEvidence(ctx, tx, actor, projectID, deliverableCauseEvidence{}, recordIDs...)
}

func (s *Service) reconcileDeliverableNodesWithCauseEvidence(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string,
	evidence deliverableCauseEvidence, recordIDs ...string,
) (map[string]bool, error) {
	if evidence.inherited != (completedRecordCause{}) && !evidence.inherited.matches(ctx, tx, actor, projectID, recordIDs) {
		return nil, crossSpaceSyncWriteDenied()
	}
	if len(recordIDs) == 0 {
		return nil, nil
	}
	outer, _ := ctx.Value(deliverableReconciliationKey{}).(*deliverableReconciliation)
	if outer != nil && outer.tx == tx && outer.tenantID == actor.TenantID() && outer.projectID == projectID {
		for _, id := range recordIDs {
			outer.pending[id] = true
		}
		return nil, nil
	}
	queue := &deliverableReconciliation{tx: tx, tenantID: actor.TenantID(), projectID: projectID, pending: make(map[string]bool, len(recordIDs))}
	for _, id := range recordIDs {
		queue.pending[id] = true
	}
	ctx = context.WithValue(ctx, deliverableReconciliationKey{}, queue)
	system := workitembiz.Actor{SystemTenantID: actor.TenantID()}
	cause := evidence.inherited.cause
	if command := automationActionFrom(ctx, actor); command != nil && automationCommandMatchesProject(command, tx, actor, projectID) {
		cause = automationmodel.Cause{ProjectID: projectID, RunID: command.RunID}
	}
	ctx = automationtx.WithCause(ctx, tx, actor.TenantID(), cause)
	collectCause := evidence.collectPrerequisiteCauses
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
			completed, err := s.reconcileOneDeliverableNodeFlow(ctx, access, id, collectCause)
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
	rows, err := queue.tx.QueryContext(ctx, `WITH RECURSIVE generated(record_id) AS (
		SELECT id FROM records WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])
			AND archived_at IS NULL AND deleted_at IS NULL
		UNION
		SELECT g.deliverable_id FROM generated
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,generated.record_id)
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id)=($1,$2,r.id)
		WHERE g.binding_state='attached' AND r.archived_at IS NULL AND r.deleted_at IS NULL
			AND ((g.source_node_id='' AND g.source_config_revision=r.config_revision) OR
			(g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)=
				(r.flow_config_revision,r.flow_key,`+workitemtx.RecordWorkflowEpochForRecordSQL+`)))
	), affected(id) AS (
		SELECT unnest($3::uuid[])
		UNION SELECT record_id FROM generated
		UNION SELECT r.id FROM generated
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,generated.record_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,g.source_id)
		WHERE g.binding_state='attached' AND ((g.source_node_id='' AND g.source_config_revision=r.config_revision) OR
			(g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)=
				(r.flow_config_revision,r.flow_key,`+workitemtx.RecordWorkflowEpochForRecordSQL+`)))
		UNION SELECT receipt.source_record_id FROM record_review_issues receipt
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(receipt.tenant_id,receipt.project_id,receipt.source_record_id)
		WHERE (receipt.tenant_id,receipt.project_id)=($1,$2) AND receipt.issue_record_id=ANY($3::uuid[])
			AND `+reviewtx.CurrentReviewIssueSourceSQL+`
		UNION SELECT target_record_id FROM record_plan_activity_dependencies
		WHERE (tenant_id,project_id)=($1,$2) AND predecessor_record_id=ANY($3::uuid[])
		UNION SELECT task_id FROM task_dependencies WHERE (tenant_id,project_id)=($1,$2) AND predecessor_id=ANY($3::uuid[])
	)
	SELECT r.id FROM affected JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,affected.id)
	JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)=
		(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	WHERE r.archived_at IS NULL AND r.deleted_at IS NULL AND r.terminated_at IS NULL AND r.frozen_at IS NULL AND f.snapshot#>'{nodeFlow,nodes}' @> '[{"autoCompleteOnDeliverables":true}]'::jsonb
	ORDER BY r.id`, queue.tenantID, queue.projectID, seeds)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func (s *Service) reconcileOneDeliverableNodeFlow(ctx context.Context, access recordAccess, id string, collectCause bool) (bool, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	before, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, id)
	if err != nil {
		return false, err
	}
	if before.Termination != nil || before.Freeze != nil {
		return false, nil
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID(), projectID, id)
	if err != nil {
		return false, err
	}
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	definitions := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	current := state.CurrentAttempts()
	for node, index := range graph.DeliverableCompletionCandidates(definitions, state, current) {
		command, err := s.authorizeDeliverableNodeCompletion(ctx, access, before, node, state.Attempts[index], collectCause)
		if err != nil {
			if blockedDeliverableAutomaticCompletion(err) {
				continue
			}
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "SAVEPOINT deliverable_automatic_node"); err != nil {
			return false, err
		}
		err = s.completeDeliverableNode(ctx, command, access, before, flow, graph, state, current, collectCause)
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

type deliverableNodeCompletion struct {
	tx                                        *sql.Tx
	tenantID, projectID, recordID, workflowID string
	recordRevision                            int64
	attempt                                   recordNodeAttemptRef
	cause                                     automationmodel.Cause
}

func (s *Service) authorizeDeliverableNodeCompletion(ctx context.Context, access recordAccess, before workitembiz.Record, node configmodel.ProjectWorkflowNode,
	attempt configmodel.RecordNodeAttempt, collectCause bool,
) (deliverableNodeCompletion, error) {
	if access.tx == nil || before.ID == "" || before.WorkflowID == "" || before.Revision < 1 ||
		!workitemmodel.IsDeliverableAutomaticAttempt(node, attempt) {
		return deliverableNodeCompletion{}, invalidDeliverableNodeCompletion()
	}
	cause, err := s.checkDeliverableAutomaticNode(ctx, access, before, node, attempt, collectCause)
	if err != nil {
		return deliverableNodeCompletion{}, err
	}
	return deliverableNodeCompletion{
		tx: access.tx, tenantID: access.actor.TenantID(), projectID: access.projectID,
		recordID: before.ID, workflowID: before.WorkflowID, recordRevision: before.Revision,
		attempt: recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}, cause: cause,
	}, nil
}

func (command deliverableNodeCompletion) finish(access recordAccess, before workitembiz.Record, attempt *configmodel.RecordNodeAttempt, outgoing []configmodel.ProjectNodeEdge, now time.Time) error {
	if attempt == nil || command.tx == nil || command.tx != access.tx || command.tenantID != access.actor.TenantID() ||
		command.projectID != access.projectID || command.recordID != before.ID || command.workflowID != before.WorkflowID ||
		command.recordRevision != before.Revision || command.attempt.NodeID != attempt.NodeID || command.attempt.Attempt != attempt.Attempt ||
		attempt.State != nodeActive || attempt.InvalidatedAt != nil || attempt.ArchivedByWorkflowMigration || len(attempt.Votes) != 0 {
		return invalidDeliverableNodeCompletion()
	}
	workitemmodel.FinishRecordNodeAttempt(attempt, outgoing, before.Values, now)
	return nil
}

func invalidDeliverableNodeCompletion() error {
	return conflict("node_attempt_conflict", "节点已进入别的流程版本或处理轮次")
}

func (command deliverableNodeCompletion) auditScope() workitemtx.DeliverableNodeAuditScope {
	return workitemtx.DeliverableNodeAuditScope{Tx: command.tx, TenantID: command.tenantID, ProjectID: command.projectID}
}

func (command deliverableNodeCompletion) completionAudit(before workitembiz.Record, mutation recordNodeMutation, activated []configmodel.RecordNodeAttempt) workitemtx.DeliverableNodeAudit {
	audit := workitemtx.NewDeliverableNodeAudit(command.auditScope(), mutation.record, activated)
	audit.Resource.Revision++
	audit.Completed = command.attempt
	audit.StatusFrom, audit.StatusTo = before.Status, mutation.record.Status
	audit.StatusToCategory = statusCategory(mutation.record.Workflow, mutation.record.Status)
	return audit
}

func (s *Service) completeDeliverableNode(ctx context.Context, command deliverableNodeCompletion, access recordAccess, before workitembiz.Record, flow recordFlowSnapshot,
	graph recordNodeGraph, state recordNodeState, current map[string]int, collectCause bool,
) error {
	index, exists := current[command.attempt.NodeID]
	if !exists || index < 0 || index >= len(state.Attempts) {
		return invalidDeliverableNodeCompletion()
	}
	candidate := recordNodeState{Attempts: slices.Clone(state.Attempts)}
	candidateCurrent := maps.Clone(current)
	mutation := recordNodeMutation{record: before, openedFrom: len(candidate.Attempts), collectAutomationCause: collectCause}
	now := nodeActionTime()
	attempt := &candidate.Attempts[index]
	if err := command.finish(access, before, attempt, graph.Outgoing[command.attempt.NodeID], now); err != nil {
		return err
	}
	mutation.captureCompletion(attempt, false)
	mutation.completionData["completionTrigger"] = "deliverables"
	if err := s.advanceRecordNodeStarts(ctx, access.tx, command.tenantID, command.projectID, command.recordID,
		graph, &candidate, candidateCurrent, now, collectCause); err != nil {
		return err
	}
	mutation.record.Status = candidate.Status(flow, candidateCurrent)
	cause, err := s.checkRecordNodeMutationFinish(ctx, access, before, mutation, true)
	if err != nil {
		return err
	}
	cause = automationmodel.MergeCause(automationmodel.MergeCause(automationtx.CauseFrom(ctx, access.tx, command.tenantID), command.cause), cause)
	ctx = automationtx.WithCause(ctx, access.tx, command.tenantID, cause)
	audit := command.completionAudit(before, mutation, candidate.Attempts[mutation.openedFrom:])
	if err := s.persistDeliverableNodeCompletion(workitemtx.WithDeliverableNodeAudit(ctx, audit), command, access, before, candidate, &mutation); err != nil {
		return err
	}
	ctx = automationtx.WithCause(ctx, access.tx, command.tenantID, mutation.automationCause)
	wake := workitemtx.WithDeliverableNodeWakeAudit(ctx, command.auditScope())
	if s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStartsForCompletedTask != nil {
		return s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStartsForCompletedTask(
			wake, access.tx, access.actor, access.projectID, before, mutation.record, collectCause, false)
	}
	return nil
}

func (s *Service) persistDeliverableNodeCompletion(ctx context.Context, command deliverableNodeCompletion, access recordAccess, before workitembiz.Record,
	state recordNodeState, mutation *recordNodeMutation,
) error {
	var err error
	mutation.record.Revision, err = (recordCommandWriter{effects: s.recordWrites}).UpdateDeliverableNodeStatusTx(ctx, command.tx,
		command.tenantID, command.projectID, command.recordID, mutation.record.Status, command.recordRevision, command.workflowID)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return err
	}
	return s.persistRecordNodeLedgerAndEvents(ctx, access, before, state, mutation, nil)
}

func (s *Service) checkDeliverableAutomaticNode(ctx context.Context, access recordAccess, before workitembiz.Record, node configmodel.ProjectWorkflowNode,
	attempt configmodel.RecordNodeAttempt, collectCause bool,
) (automationmodel.Cause, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if err := s.requireReviewIssuesClosed(ctx, access, before.ID, node, attempt.Attempt); err != nil {
		return automationmodel.Cause{}, err
	}
	var proofCause automationmodel.Cause
	if s.planningHooks.PlanDeliverableAndSchedule.CheckPlanDeliverablesCompleted != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanDeliverablesCompleted(
			ctx, tx, actor.TenantID(), projectID, before, node.ID, node.PlanDeliverables, collectCause)
		if err != nil {
			return automationmodel.Cause{}, err
		}
		proofCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	startCause, err := s.checkRecordNodeCompletionStart(ctx, access, before, collectCause)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	var finishCause automationmodel.Cause
	if s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors(
			ctx, tx, actor.TenantID(), projectID, before.ID, node.ID, false, true, collectCause)
		if err != nil {
			return automationmodel.Cause{}, err
		}
		finishCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	spaceCause, err := checkCrossSpaceFlowPrerequisites(ctx, access, before.ID, crossspacemodel.CrossSpaceFlowTarget{NodeID: node.ID}, collectCause)
	if err != nil || !collectCause {
		return automationmodel.Cause{}, err
	}
	activationCause, err := recordNodeActivationAutomationCause(ctx, tx, actor.TenantID(), projectID, before, attempt)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	cause := automationmodel.MergeCause(automationmodel.MergeCause(startCause, finishCause), spaceCause)
	return automationmodel.MergeCause(automationmodel.MergeCause(cause, activationCause), proofCause), nil
}

func blockedDeliverableAutomaticCompletion(err error) bool {
	var domain *errs.Error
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
