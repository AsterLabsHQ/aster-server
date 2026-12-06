package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const crossProjectNodeStartActorID = "cross-project-node-start"

// RunNextCrossProjectNodeStart reconciles one due target under its project write lock.
// On a reconciliation error it keeps the job with a retry delay, even though the caller also receives the error.
func (s *Store) RunNextCrossProjectNodeStart(ctx context.Context) (bool, error) {
	ctx = s.withNotificationWriter(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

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
	if active, err := lockedProjectScopeActive(ctx, tx, tenantID, projectID); err != nil || !active {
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
	command := nodeStartReconciliation{tx: tx, tenantID: tenantID, projectID: projectID, recordID: recordID}
	if err := command.consume(ctx, jobID); err != nil {
		// Restore the pre-reconciliation state and park only this job so unrelated ready work can proceed.
		if retryErr := deferCrossProjectNodeStart(ctx, tx, jobID, attempts); retryErr != nil {
			return false, errors.Join(err, retryErr)
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return false, errors.Join(err, commitErr)
		}
		return true, fmt.Errorf("cross-project node start reconciliation: %w", err)
	}
	if err := tx.Commit(); err != nil {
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
		actor := Principal{TenantID: command.tenantID}
		evidence := deliverableCauseEvidence{collectPrerequisiteCauses: true}
		if _, err := reconcileDeliverableNodesWithCauseEvidence(ctx, tx, actor, projectID, evidence, recordID); err != nil {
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
