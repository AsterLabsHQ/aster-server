package planning

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/workitemkit"
)

// nodeStartReconciliation is issued from a locked queue target or after
// reading the current dependents of a completion in the same project.
type nodeStartReconciliation struct {
	service                       *Service
	tx                            *sql.Tx
	tenantID, projectID, recordID string
	cause                         automationkit.Cause
}

// RunNextCrossProjectNodeStart reconciles one due target under its project write lock.
// On a reconciliation error it keeps the job with a retry delay, even though the caller also receives the error.
func (s *Service) RunNextCrossProjectNodeStart(ctx context.Context) (bool, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
	transaction, err := platformdb.BeginManaged(ctx, s.tx.DB(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx

	var tenantID, projectID string
	err = tx.QueryRowContext(ctx, `SELECT p.tenant_id, p.id
		FROM cross_project_node_start_jobs AS job
		JOIN projects AS p ON (p.tenant_id,p.id)=(job.tenant_id,job.project_id)
		WHERE job.ready_at <= now() AND p.deleted_at IS NULL AND project_scope_is_active(p.tenant_id, p.id)
		ORDER BY job.ready_at, job.id LIMIT 1 FOR UPDATE OF p SKIP LOCKED`).Scan(&tenantID, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$2)`, tenantID, projectID).Scan(&active); err != nil || !active {
		return false, err
	}

	// Reload after acquiring the project lock so concurrent workers cannot consume a stale selection.
	var jobID int64
	var recordID string
	var attempts int
	err = tx.QueryRowContext(ctx, `SELECT id, record_id, attempts FROM cross_project_node_start_jobs
		WHERE (tenant_id,project_id)=($1,$2) AND ready_at <= now()
		ORDER BY ready_at, id LIMIT 1`, tenantID, projectID).Scan(&jobID, &recordID, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if _, err := tx.ExecContext(ctx, `SAVEPOINT cross_project_node_start`); err != nil {
		return false, err
	}
	command := nodeStartReconciliation{service: s, tx: tx, tenantID: tenantID, projectID: projectID, recordID: recordID}
	if err := command.consume(ctx, jobID); err != nil {
		// Restore the pre-reconciliation state and park only this job so unrelated ready work can proceed.
		if retryErr := deferCrossProjectNodeStart(ctx, tx, jobID, attempts); retryErr != nil {
			return false, errors.Join(err, retryErr)
		}
		if commitErr := transaction.Commit(); commitErr != nil {
			return false, errors.Join(err, commitErr)
		}
		return true, fmt.Errorf("cross-project node start reconciliation: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (command nodeStartReconciliation) consume(ctx context.Context, jobID int64) error {
	tx, projectID, recordID := command.tx, command.projectID, command.recordID
	var hasNodeStartDependency, hasCompletionDependency bool
	err := tx.QueryRowContext(ctx, `SELECT
		COALESCE(bool_or(dependency.kind='finish_to_start' AND dependency.target_node_id<>''),false),
		COALESCE(bool_or(dependency.kind='finish_to_finish' OR dependency.target_node_id=''),false)
		FROM cross_project_plan_dependencies AS dependency
		JOIN records AS target ON (target.tenant_id,target.project_id,target.id) =
			(dependency.tenant_id,dependency.target_project_id,dependency.target_record_id)
		WHERE (dependency.tenant_id,dependency.target_project_id,dependency.target_record_id)=($1,$2,$3)
			AND target.archived_at IS NULL AND target.deleted_at IS NULL`, command.tenantID, projectID, recordID).Scan(&hasNodeStartDependency, &hasCompletionDependency)
	if err != nil {
		return err
	}
	if hasNodeStartDependency {
		if err := command.reconcile(ctx); err != nil {
			return err
		}
	}
	if hasNodeStartDependency || hasCompletionDependency {
		pipeline := command.service.effectiveWorkItem(ctx).RecordPipeline
		if pipeline == nil {
			return errors.New("workitem record pipeline is required")
		}
		actor := workitemkit.Actor{SystemTenantID: command.tenantID}
		evidence := workitemkit.DeliverableCauseEvidence{CollectPrerequisiteCauses: true}
		if _, err := pipeline.ReconcileDeliverableNodesWithCauseEvidenceTx(ctx, tx, actor, projectID, evidence, recordID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM cross_project_node_start_jobs WHERE id=$1
		AND (tenant_id,project_id,record_id)=($2,$3,$4)`, jobID, command.tenantID, projectID, recordID)
	return err
}

func deferCrossProjectNodeStart(ctx context.Context, tx *sql.Tx, jobID int64, attempts int) error {
	if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT cross_project_node_start`); err != nil {
		return err
	}
	delaySeconds := min(60, 1<<min(attempts, 6))
	_, err := tx.ExecContext(ctx, `UPDATE cross_project_node_start_jobs
		SET attempts=$2, ready_at=clock_timestamp() + $3::integer * interval '1 second'
		WHERE id=$1`, jobID, min(attempts, 6)+1, delaySeconds)
	return err
}

func (command nodeStartReconciliation) reconcile(ctx context.Context) error {
	access := newSystemPlanAccess(command.tx, command.tenantID, command.projectID, command.service.effectiveWorkItem(ctx), command.service.projectEvents, command.service.automationDates)
	return reconcileRecordNodeStartAttemptsWithCauses(ctx, access, command.recordID, false, true, &command)
}

func (command nodeStartReconciliation) appendActivations(ctx context.Context, access planAccess, record workitemkit.Record, attempts []configmodel.RecordNodeAttempt) error {
	if record.ID != command.recordID {
		return errors.New("node start record is outside reconciliation scope")
	}
	for _, attempt := range attempts {
		if attempt.State != workitemkit.NodeActive {
			continue
		}
		proof := planningkit.NodeStartEventProof{
			Tx:         command.tx,
			TenantID:   command.tenantID,
			ProjectID:  command.projectID,
			RecordID:   command.recordID,
			Revision:   record.Revision,
			WorkflowID: record.WorkflowID,
			NodeID:     attempt.NodeID,
			Attempt:    attempt.Attempt,
		}
		eventContext := planningkit.WithNodeStartEventProof(ctx, proof)
		cause := automationkit.MergeCause(command.cause, attempt.AutomationCause)
		eventContext = automationkit.WithCause(eventContext, command.tx, command.tenantID, cause)
		if err := appendRecordNodeActivated(eventContext, access, record, attempt); err != nil {
			return err
		}
	}
	return nil
}

func reconcileRecordNodeStartAttemptsWithCauses(ctx context.Context, access planAccess, recordID string,
	reuseRevision, collectCause bool, command *nodeStartReconciliation) error {
	record, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, recordID)
	if err != nil {
		return err
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, state, err := reader.LoadRequiredRecordNodeFlowTx(ctx, access.tx, access.tenantID(), access.projectID, recordID)
	if err != nil {
		return err
	}
	current := state.CurrentAttempts()
	if len(workitemkit.RecordNodeWaitingForStart(flow, state, current)) == 0 {
		return nil
	}
	openedFrom := len(state.Attempts)
	graph := workitemkit.CompileRecordNodeGraph(*flow.NodeFlow)
	if err := advanceRecordNodeStartsWithCauses(ctx, access.tx, access.tenantID(), access.projectID, recordID, graph, &state, current, workitemkit.NodeActionTime(), collectCause); err != nil {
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
	if err := reader.SaveRecordNodeStateTx(ctx, access.tx, access.tenantID(), access.projectID, record.ID, state); err != nil {
		return err
	}
	activated := state.Attempts[openedFrom:]
	if command != nil {
		return command.appendActivations(ctx, access, record, activated)
	}
	ctx = workitemkit.BindDeliverableWakeActivationAudit(ctx, access.tx, access.tenantID(), access.memberID(), access.actor.IsApplication(), access.projectID, record, activated)
	for _, attempt := range activated {
		if attempt.State != workitemkit.NodeActive {
			continue
		}
		if err := appendRecordNodeActivated(ctx, access, record, attempt); err != nil {
			return err
		}
	}
	return nil
}

func appendRecordNodeActivated(ctx context.Context, access planAccess, record workitemkit.Record, attempt configmodel.RecordNodeAttempt) error {
	cause := attempt.AutomationCause
	if workitemkit.DeliverableNodeActivationInheritsCause(ctx, access.tx, access.tenantID(), access.memberID(), access.actor.IsApplication(), access.projectID, record, attempt) {
		cause = automationkit.MergeCause(automationkit.CauseFrom(ctx, access.tx, access.tenantID()), cause)
	}
	eventCtx := automationkit.WithCause(ctx, access.tx, access.tenantID(), cause)
	return access.appendRecordEvent(eventCtx, record, "work_item.node_activated", map[string]any{
		"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": record.WorkflowID,
	})
}

func (s *Service) effectiveWorkItem(ctx context.Context) workitemkit.Writer {
	writer := s.workItemWriter()
	ctxWriter := workitemkit.WriterFrom(ctx)
	if writer.RecordPipeline == nil {
		writer.RecordPipeline = ctxWriter.RecordPipeline
	}
	if writer.RecordCommands == nil {
		writer.RecordCommands = ctxWriter.RecordCommands
	}
	if writer.RecordNodeReads == nil {
		writer.RecordNodeReads = ctxWriter.RecordNodeReads
	}
	if writer.IdempotencyReceipts == nil {
		writer.IdempotencyReceipts = ctxWriter.IdempotencyReceipts
	}
	return writer
}

func (s *Service) wakePlanNodeStartsWithEvidence(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, completedTaskIDs []string, collectCause, internal bool) ([]string, error) {
	if len(completedTaskIDs) == 0 {
		return nil, nil
	}
	owners, err := listCompletedTaskPlanNodeWakeOwners(ctx, tx, actor.TenantID(), projectID, completedTaskIDs)
	if err != nil {
		return nil, err
	}
	access := newPlanAccess(tx, actor, projectID, s.effectiveWorkItem(ctx), s.projectEvents, s.automationDates)
	for _, ownerID := range owners {
		if internal {
			command := nodeStartReconciliation{
				service:   s,
				tx:        tx,
				tenantID:  actor.TenantID(),
				projectID: projectID,
				recordID:  ownerID,
				cause:     automationkit.CauseFrom(ctx, tx, actor.TenantID()),
			}
			if err := command.reconcile(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if err := reconcileRecordNodeStartAttemptsWithCauses(ctx, access, ownerID, false, collectCause, nil); err != nil {
			return nil, err
		}
	}
	return owners, nil
}
