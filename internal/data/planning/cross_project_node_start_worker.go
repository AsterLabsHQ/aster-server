package planning

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// nodeStartReconciliation is issued from a locked queue target or after
// reading the current dependents of a completion in the same project.
type nodeStartReconciliation struct {
	service                       *Service
	tx                            *sql.Tx
	tenantID, projectID, recordID string
	cause                         automationmodel.Cause
}

// RunNextCrossProjectNodeStart reconciles one due target under its project write lock.
// On a reconciliation error it keeps the job with a retry delay, even though the caller also receives the error.
func (s *Service) RunNextCrossProjectNodeStart(ctx context.Context) (bool, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	const queue = "cross_project_node_start"
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT job.tenant_id,job.project_id,job.id,job.record_id
		FROM cross_project_node_start_jobs job JOIN active_projects p ON (p.tenant_id,p.id)=(job.tenant_id,job.project_id)
		WHERE job.ready_at<=statement_timestamp()
		AND NOT EXISTS (SELECT 1 FROM background_job_leases lease
			WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=($1,job.tenant_id,job.project_id,job.id::text)
			AND (lease.blocked_at IS NOT NULL OR lease.available_at>statement_timestamp() OR lease.leased_until>statement_timestamp()))
		ORDER BY job.ready_at,job.id LIMIT 16`, queue)
	if err != nil {
		return false, err
	}
	type candidate struct {
		key      jobs.Key
		id       int64
		recordID string
	}
	candidates, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (candidate, error) {
		result := candidate{key: jobs.Key{Queue: queue}}
		err := row.Scan(&result.key.TenantID, &result.key.ScopeID, &result.id, &result.recordID)
		result.key.ID = strconv.FormatInt(result.id, 10)
		return result, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: time.Second, RetryLimit: time.Minute})
	for _, candidate := range candidates {
		lease, err := store.Claim(ctx, candidate.key)
		if err != nil {
			return false, err
		}
		if lease == nil {
			continue
		}
		worked, err := s.runClaimedCrossProjectNodeStart(ctx, store, lease, candidate.id, candidate.recordID)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

func (s *Service) runClaimedCrossProjectNodeStart(ctx context.Context, store *jobs.Store, lease *jobs.Lease, jobID int64, recordID string) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		_ = store.Release(ctx, lease)
	}()
	key := lease.Key
	var worked bool
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var active bool
		err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active(tenant_id,id) FROM projects
			WHERE (tenant_id,id)=($1,$2) FOR UPDATE SKIP LOCKED`, key.TenantID, key.ScopeID).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !active {
			return nil
		}
		if err != nil {
			return err
		}
		var present int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM cross_project_node_start_jobs
			WHERE (tenant_id,project_id,id,record_id)=($1,$2,$3,$4) AND ready_at<=statement_timestamp()
			FOR UPDATE SKIP LOCKED`, key.TenantID, key.ScopeID, jobID, recordID).Scan(&present)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		command := nodeStartReconciliation{service: s, tx: tx, tenantID: key.TenantID, projectID: key.ScopeID, recordID: recordID}
		if err := command.consume(ctx, jobID); err != nil {
			return err
		}
		worked = true
		return store.Complete(ctx, tx, lease)
	})
	if err == nil {
		return worked, nil
	}
	if errors.Is(err, jobs.ErrLeaseLost) {
		return false, nil
	}
	settle, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	settleErr := s.tx.ReadWrite(settle, func(tx *sql.Tx) error {
		var present int64
		err := tx.QueryRowContext(settle, `SELECT id FROM cross_project_node_start_jobs
			WHERE (tenant_id,project_id,id,record_id)=($1,$2,$3,$4) FOR UPDATE`,
			key.TenantID, key.ScopeID, jobID, recordID).Scan(&present)
		if errors.Is(err, sql.ErrNoRows) {
			return store.Complete(settle, tx, lease)
		}
		if err != nil {
			return err
		}
		failure, err := store.FailTx(settle, tx, lease, "cross_project_node_start_error")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(settle, `UPDATE cross_project_node_start_jobs
			SET attempts=$2,ready_at=COALESCE($3::timestamptz,ready_at) WHERE id=$1`,
			jobID, failure.Attempt, failure.NextAttemptAt)
		return err
	})
	if errors.Is(settleErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	return true, fmt.Errorf("cross-project node start reconciliation: %w", errors.Join(err, settleErr))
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
			AND target.archived_at IS NULL AND target.deleted_at IS NULL
			AND target.terminated_at IS NULL AND target.frozen_at IS NULL`, command.tenantID, projectID, recordID).Scan(&hasNodeStartDependency, &hasCompletionDependency)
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
		actor := workitemmodel.Actor{SystemTenantID: command.tenantID}
		evidence := workitemmodel.DeliverableCauseEvidence{CollectPrerequisiteCauses: true}
		if _, err := pipeline.ReconcileDeliverableNodesWithCauseEvidenceTx(ctx, tx, actor, projectID, evidence, recordID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM cross_project_node_start_jobs WHERE id=$1
		AND (tenant_id,project_id,record_id)=($2,$3,$4)`, jobID, command.tenantID, projectID, recordID)
	return err
}

func (command nodeStartReconciliation) reconcile(ctx context.Context) error {
	access := newSystemPlanAccess(command.tx, command.tenantID, command.projectID, command.service.effectiveWorkItem(ctx), command.service.projectEvents, command.service.automationDates)
	return reconcileRecordNodeStartAttemptsWithCauses(ctx, access, command.recordID, false, true, &command)
}

func (command nodeStartReconciliation) appendActivations(ctx context.Context, access planAccess, record workitemmodel.Record, attempts []configmodel.RecordNodeAttempt) error {
	if record.ID != command.recordID {
		return errors.New("node start record is outside reconciliation scope")
	}
	for _, attempt := range attempts {
		if attempt.State != workitemmodel.NodeActive {
			continue
		}
		proof := planningtx.NodeStartEventProof{
			Tx:         command.tx,
			TenantID:   command.tenantID,
			ProjectID:  command.projectID,
			RecordID:   command.recordID,
			Revision:   record.Revision,
			WorkflowID: record.WorkflowID,
			NodeID:     attempt.NodeID,
			Attempt:    attempt.Attempt,
		}
		eventContext := planningtx.WithNodeStartEventProof(ctx, proof)
		cause := automationmodel.MergeCause(command.cause, attempt.AutomationCause)
		eventContext = automationtx.WithCause(eventContext, command.tx, command.tenantID, cause)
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
	if record.Termination != nil || record.Freeze != nil {
		return nil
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
	if len(workitemmodel.RecordNodeWaitingForStart(flow, state, current)) == 0 {
		return nil
	}
	openedFrom := len(state.Attempts)
	graph := workitemmodel.CompileRecordNodeGraph(*flow.NodeFlow)
	if err := advanceRecordNodeStartsWithCauses(ctx, access.tx, access.tenantID(), access.projectID, recordID, graph, &state, current, workitemmodel.NodeActionTime(), collectCause); err != nil {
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
	ctx = workitemtx.BindDeliverableWakeActivationAudit(ctx, access.tx, access.tenantID(), access.memberID(), access.actor.IsApplication(), access.projectID, record, activated)
	for _, attempt := range activated {
		if attempt.State != workitemmodel.NodeActive {
			continue
		}
		if err := appendRecordNodeActivated(ctx, access, record, attempt); err != nil {
			return err
		}
	}
	return nil
}

func appendRecordNodeActivated(ctx context.Context, access planAccess, record workitemmodel.Record, attempt configmodel.RecordNodeAttempt) error {
	cause := attempt.AutomationCause
	if workitemtx.DeliverableNodeActivationInheritsCause(ctx, access.tx, access.tenantID(), access.memberID(), access.actor.IsApplication(), access.projectID, record, attempt) {
		cause = automationmodel.MergeCause(automationtx.CauseFrom(ctx, access.tx, access.tenantID()), cause)
	}
	eventCtx := automationtx.WithCause(ctx, access.tx, access.tenantID(), cause)
	return access.appendRecordEvent(eventCtx, record, "work_item.node_activated", map[string]any{
		"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": record.WorkflowID,
	})
}

func (s *Service) effectiveWorkItem(ctx context.Context) workitemtx.Writer {
	writer := s.workItemWriter()
	ctxWriter := workitemtx.WriterFrom(ctx)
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

func (s *Service) wakePlanNodeStartsWithEvidence(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, completedTaskIDs []string, collectCause, internal bool) ([]string, error) {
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
				cause:     automationtx.CauseFrom(ctx, tx, actor.TenantID()),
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
