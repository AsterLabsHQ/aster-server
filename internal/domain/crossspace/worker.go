package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ones.local/backend/internal/crossspacekit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/jobs"
)

const (
	crossSpaceSyncSucceeded = "succeeded"
	crossSpaceSyncSkipped   = "skipped"
	crossSpaceSyncFailed    = "failed"
	crossSpaceSyncAttempts  = 5
)

type (
	crossSpaceSyncJob              = crossspacekit.SyncJob
	crossSpaceSyncEnqueueCandidate = crossspacekit.SyncEnqueueCandidate
	crossSpaceNodeSyncJobData      = crossspacekit.NodeSyncJobData
	crossSpaceNodeSyncSnapshot     = crossspacekit.NodeSyncSnapshot
)

// RunNextCrossSpaceSync discovers ready jobs without locks. Record-local
// field writes can share the project and space locks.
func (s *Service) RunNextCrossSpaceSync(ctx context.Context) (bool, error) {
	ctx = s.transactionContext(ctx)
	const queue = "cross_space_sync"
	rows, err := s.db.QueryContext(ctx, `SELECT job.tenant_id, job.id, job.source_project_id, job.target_project_id,
		job.source_record_id, job.target_record_id, job.workflow_rule_id = '' AND job.node_sync IS NULL
		FROM cross_space_sync_jobs job
		LEFT JOIN projects source ON (source.tenant_id, source.id) = (job.tenant_id, job.source_project_id)
		LEFT JOIN projects target ON (target.tenant_id, target.id) = (job.tenant_id, job.target_project_id)
		WHERE job.status = 'pending' AND job.next_attempt_at <= now()
		AND (source.id IS NULL OR project_scope_is_active(source.tenant_id, source.id))
		AND (target.id IS NULL OR project_scope_is_active(target.tenant_id, target.id))
		AND NOT EXISTS (SELECT 1 FROM background_job_leases lease
			WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=($1,job.tenant_id,job.target_project_id,job.id)
			AND (lease.blocked_at IS NOT NULL OR lease.available_at>statement_timestamp() OR lease.leased_until>statement_timestamp()))
		ORDER BY job.next_attempt_at, job.created_at, job.tenant_id, job.id LIMIT 16`, queue)
	if err != nil {
		return false, err
	}
	candidates, err := platformdb.ScanRows(rows, func(row scanner) (crossSpaceSyncJob, error) {
		var job crossSpaceSyncJob
		err := row.Scan(&job.TenantID, &job.ID, &job.SourceProjectID, &job.TargetProjectID,
			&job.SourceRecordID, &job.TargetRecordID, &job.SharedProjects)
		return job, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.db, jobs.Policy{MaxAttempts: crossSpaceSyncAttempts, RetryBase: time.Second, RetryLimit: time.Minute})
	for _, candidate := range candidates {
		key := jobs.Key{Queue: queue, TenantID: candidate.TenantID, ScopeID: candidate.TargetProjectID, ID: candidate.ID}
		lease, err := store.Claim(ctx, key)
		if err != nil {
			return false, err
		}
		if lease == nil {
			continue
		}
		worked, err := s.runClaimedCrossSpaceSync(ctx, candidate, store, lease)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

func (s *Service) runClaimedCrossSpaceSync(ctx context.Context, candidate crossSpaceSyncJob, store *jobs.Store, lease *jobs.Lease) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		_ = store.Release(ctx, lease)
	}()
	worked, err := s.consumeCrossSpaceSync(ctx, candidate, store, lease)
	if candidate.SharedProjects && errors.Is(err, crossspacekit.ErrFieldSyncNeedsExclusiveProjects) {
		// The shared transaction ended before acquiring exclusive project locks.
		candidate.SharedProjects = false
		worked, err = s.consumeCrossSpaceSync(ctx, candidate, store, lease)
	}
	if err == nil {
		return worked, nil
	}
	if errors.Is(err, jobs.ErrLeaseLost) {
		return false, nil
	}
	settle, cancel := jobs.SettlementContext(ctx)
	defer cancel()
	transaction, settleErr := platformdb.BeginManaged(settle, s.db, nil)
	if settleErr != nil {
		return false, errors.Join(err, settleErr)
	}
	defer transaction.Rollback()
	settleErr = s.settleCrossSpaceSyncFailure(settle, transaction, candidate, store, lease)
	if errors.Is(settleErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	return true, fmt.Errorf("apply cross-space sync job: %w", errors.Join(err, settleErr))
}

func (s *Service) settleCrossSpaceSyncFailure(ctx context.Context, transaction *platformdb.ManagedTx,
	job crossSpaceSyncJob, store *jobs.Store, lease *jobs.Lease,
) error {
	tx := transaction.Tx
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM cross_space_sync_jobs
		WHERE (tenant_id,id,source_project_id,target_project_id)=($1,$2,$3,$4) AND status='pending'
		FOR UPDATE`, job.TenantID, job.ID, job.SourceProjectID, job.TargetProjectID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		if err := store.Complete(ctx, tx, lease); err != nil {
			return err
		}
		return transaction.Commit()
	}
	if err != nil {
		return err
	}
	failure, err := store.FailTx(ctx, tx, lease, "cross_space_sync_error")
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE cross_space_sync_jobs
		SET status=CASE WHEN $3::boolean THEN 'failed' ELSE 'pending' END,
			code=CASE WHEN $3::boolean THEN 'attempts_exhausted' ELSE 'retryable_error' END,
			attempts=attempts+1,updated_at=clock_timestamp(),next_attempt_at=COALESCE($4::timestamptz,next_attempt_at),
			finished_at=CASE WHEN $3::boolean THEN clock_timestamp() END
		WHERE (tenant_id,id)=($1,$2)`, job.TenantID, job.ID, failure.Blocked, failure.NextAttemptAt)
	if err != nil {
		return err
	}
	return transaction.Commit()
}

func (s *Service) consumeCrossSpaceSync(ctx context.Context, candidate crossSpaceSyncJob, store *jobs.Store, lease *jobs.Lease) (bool, error) {
	transaction, err := platformdb.BeginManaged(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	if err := s.collaborators.Relations.LockTenantDirectory(ctx, tx, candidate.TenantID); err != nil {
		return false, err
	}
	type endpoint struct {
		spaceID string
		active  bool
	}
	const projects = `SELECT space_id, project_scope_is_active(tenant_id, id)
		FROM projects WHERE tenant_id = $1 AND id IN ($2, $3) ORDER BY id COLLATE "C"`
	var rows *sql.Rows
	if candidate.SharedProjects {
		rows, err = tx.QueryContext(ctx, projects+` FOR SHARE SKIP LOCKED`, candidate.TenantID, candidate.SourceProjectID, candidate.TargetProjectID)
	} else {
		rows, err = tx.QueryContext(ctx, projects+` FOR UPDATE SKIP LOCKED`, candidate.TenantID, candidate.SourceProjectID, candidate.TargetProjectID)
	}
	if err != nil {
		return false, err
	}
	endpoints, err := platformdb.ScanRows(rows, func(row scanner) (endpoint, error) {
		var item endpoint
		err := row.Scan(&item.spaceID, &item.active)
		return item, err
	})
	if err != nil {
		return false, err
	}
	// A recycled project retains its pending jobs for restoration. Recheck after
	// locking both endpoints because the unlocked queue selection can become stale.
	for _, item := range endpoints {
		if !item.active {
			return false, nil
		}
	}
	if len(endpoints) != 2 {
		var count int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND id IN ($2, $3)`,
			candidate.TenantID, candidate.SourceProjectID, candidate.TargetProjectID).Scan(&count)
		if err != nil || count == 2 {
			return false, err
		}
		// A receiver removed after unlink must not leave an unclaimable pending job.
	} else if endpoints[0].spaceID != endpoints[1].spaceID {
		if candidate.SharedProjects {
			err = s.collaborators.Relations.ShareActiveSpacePair(ctx, tx, candidate.TenantID, endpoints[0].spaceID, endpoints[1].spaceID)
			if code, _ := platformdb.SQLState(err); code == "55P03" {
				return false, nil
			}
		} else {
			err = s.collaborators.Relations.LockSpacePair(ctx, tx, candidate.TenantID, endpoints[0].spaceID, endpoints[1].spaceID, true)
		}
		if err != nil {
			return false, err
		}
		if candidate.SharedProjects {
			ready, err := lockCrossSpaceFieldRecords(ctx, tx, candidate)
			if err != nil || !ready {
				return false, err
			}
		}
	}

	job, err := loadReadyCrossSpaceSyncJob(ctx, tx, candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if candidate.SharedProjects && (job.WorkflowRuleID != "" || job.NodeSync != nil ||
		job.SourceRecordID != candidate.SourceRecordID || job.TargetRecordID != candidate.TargetRecordID) {
		return false, crossspacekit.ErrFieldSyncNeedsExclusiveProjects
	}
	if len(endpoints) != 2 || endpoints[0].spaceID == endpoints[1].spaceID {
		return finishCrossSpaceSync(ctx, transaction, store, lease, job, crossSpaceSyncSkipped, "endpoint_unavailable")
	}
	var relationState string
	err = tx.QueryRowContext(ctx, `SELECT state FROM cross_space_relations WHERE (tenant_id, id) = ($1, $2) FOR SHARE`,
		job.TenantID, job.RelationID).Scan(&relationState)
	if err != nil {
		return false, err
	}
	if relationState != crossSpaceRelationActive {
		return finishCrossSpaceSync(ctx, transaction, store, lease, job, crossSpaceSyncSkipped, "relation_unavailable")
	}
	return s.runCrossSpaceSyncJob(ctx, transaction, store, lease, job)
}

// Opposite-direction jobs lock the same endpoint coordinates in the same
// order. NO KEY UPDATE also permits foreign key checks on those records.
func lockCrossSpaceFieldRecords(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (bool, error) {
	_, err := tx.ExecContext(ctx, `SELECT r.id FROM records r WHERE r.tenant_id = $1
		AND (r.project_id, r.id) IN (($2, $3::uuid), ($4, $5::uuid))
		ORDER BY r.project_id COLLATE "C", r.id FOR NO KEY UPDATE OF r NOWAIT`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.TargetProjectID, job.TargetRecordID)
	// A busy record can wait for another pass without consuming an attempt.
	// A missing record still needs a terminal receipt.
	if code, _ := platformdb.SQLState(err); code == "55P03" {
		return false, nil
	}
	return err == nil, err
}

func loadReadyCrossSpaceSyncJob(ctx context.Context, tx *sql.Tx, candidate crossSpaceSyncJob) (crossSpaceSyncJob, error) {
	job := candidate
	var rawFieldIDs, rawNodeSync []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(source_event_id,''), COALESCE(target_event_id,''), relation_id, direction, grant_revision, rule_revision,
		source_definition_revision, target_definition_revision, edge_id,
		source_record_id, source_revision, target_record_id, target_revision, to_jsonb(field_ids), workflow_rule_id,
		target_node_id, target_node_attempt, node_sync
		FROM cross_space_sync_jobs WHERE (tenant_id, id, source_project_id, target_project_id) = ($1, $2, $3, $4)
		AND status = 'pending' AND next_attempt_at <= now() FOR UPDATE SKIP LOCKED`,
		job.TenantID, job.ID, job.SourceProjectID, job.TargetProjectID).Scan(&job.SourceEventID, &job.TargetEventID, &job.RelationID, &job.Direction,
		&job.GrantRevision, &job.RuleRevision, &job.SourceDefinitionRevision, &job.TargetDefinitionRevision, &job.EdgeID,
		&job.SourceRecordID, &job.SourceRevision, &job.TargetRecordID,
		&job.TargetRevision, &rawFieldIDs, &job.WorkflowRuleID, &job.TargetNodeID, &job.TargetNodeAttempt, &rawNodeSync)
	if err != nil {
		return job, err
	}
	if len(rawNodeSync) != 0 {
		if err := json.Unmarshal(rawNodeSync, &job.NodeSync); err != nil {
			return job, err
		}
	}
	return job, json.Unmarshal(rawFieldIDs, &job.FieldIDs)
}

func (s *Service) runCrossSpaceSyncJob(ctx context.Context, transaction *platformdb.ManagedTx, store *jobs.Store, lease *jobs.Lease,
	job crossSpaceSyncJob,
) (bool, error) {
	tx := transaction.Tx
	var delegated bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_audits
		WHERE tenant_id=$1 AND event_id IN ($2,$3))`, job.TenantID, job.SourceEventID, job.TargetEventID).Scan(&delegated)
	if err != nil {
		return false, err
	}
	if delegated {
		return finishCrossSpaceSync(ctx, transaction, store, lease, job, crossSpaceSyncSkipped, "agent_event")
	}
	crossedRecovery, err := s.collaborators.Worker.RecoveredSinceEnqueue(ctx, tx, job)
	if err != nil {
		return false, err
	}
	if crossedRecovery {
		return finishCrossSpaceSync(ctx, transaction, store, lease, job, crossSpaceSyncSkipped, "work_item_recovered_since_event")
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT cross_space_sync_apply`); err != nil {
		return false, err
	}
	apply := s.applyCrossSpaceSyncJob
	if job.NodeSync != nil {
		apply = s.applyCrossSpaceNodeSyncJob
	} else if job.WorkflowRuleID != "" {
		apply = s.applyCrossSpaceFlowJob
	}
	status, code, applyErr := apply(ctx, tx, job)
	if applyErr != nil {
		return false, applyErr
	}
	if status != crossSpaceSyncSucceeded && status != crossSpaceSyncSkipped && status != crossSpaceSyncFailed {
		return false, errors.New("invalid cross-space sync job outcome")
	}
	if status != crossSpaceSyncSucceeded {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT cross_space_sync_apply`); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT cross_space_sync_apply`); err != nil {
		return false, err
	}
	return finishCrossSpaceSync(ctx, transaction, store, lease, job, status, code)
}

func finishCrossSpaceSync(ctx context.Context, transaction *platformdb.ManagedTx, store *jobs.Store, lease *jobs.Lease,
	job crossSpaceSyncJob, status, code string,
) (bool, error) {
	_, err := transaction.Tx.ExecContext(ctx, `UPDATE cross_space_sync_jobs
		SET status = $3, code = $4, attempts = attempts + 1, updated_at = clock_timestamp(),
			finished_at = clock_timestamp()
		WHERE (tenant_id, id) = ($1, $2)`, job.TenantID, job.ID, status, code)
	if err != nil {
		return false, err
	}
	if err := store.Complete(ctx, transaction.Tx, lease); err != nil {
		return false, err
	}
	if err := transaction.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
