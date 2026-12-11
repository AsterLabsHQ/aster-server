package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"ones.local/backend/internal/crossspacekit"
	platformdb "ones.local/backend/internal/platform/db"
)

const (
	crossSpaceSyncPending   = "pending"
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

// RunNextCrossSpaceSync processes one ready job. Job selection takes no locks;
// the consume transaction always takes projects, spaces, job, then relation.
func (s *Service) RunNextCrossSpaceSync(ctx context.Context) (bool, error) {
	ctx = s.transactionContext(ctx)
	rows, err := s.db.QueryContext(ctx, `SELECT job.tenant_id, job.id, job.source_project_id, job.target_project_id FROM cross_space_sync_jobs job
		LEFT JOIN projects source ON (source.tenant_id, source.id) = (job.tenant_id, job.source_project_id)
		LEFT JOIN projects target ON (target.tenant_id, target.id) = (job.tenant_id, job.target_project_id)
		WHERE job.status = 'pending' AND job.next_attempt_at <= now()
		AND (source.id IS NULL OR project_scope_is_active(source.tenant_id, source.id))
		AND (target.id IS NULL OR project_scope_is_active(target.tenant_id, target.id))
		ORDER BY job.next_attempt_at, job.created_at, job.tenant_id, job.id LIMIT 16`)
	if err != nil {
		return false, err
	}
	candidates, err := platformdb.ScanRows(rows, func(row scanner) (crossSpaceSyncJob, error) {
		var job crossSpaceSyncJob
		err := row.Scan(&job.TenantID, &job.ID, &job.SourceProjectID, &job.TargetProjectID)
		return job, err
	})
	if err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		worked, err := s.consumeCrossSpaceSync(ctx, candidate)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

func (s *Service) consumeCrossSpaceSync(ctx context.Context, candidate crossSpaceSyncJob) (bool, error) {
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
	rows, err := tx.QueryContext(ctx, `SELECT space_id, project_scope_is_active(tenant_id, id) FROM projects WHERE tenant_id = $1 AND id IN ($2, $3)
		ORDER BY id COLLATE "C" FOR UPDATE SKIP LOCKED`, candidate.TenantID, candidate.SourceProjectID, candidate.TargetProjectID)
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
		if err := s.collaborators.Relations.LockSpacePair(ctx, tx, candidate.TenantID, endpoints[0].spaceID, endpoints[1].spaceID, true); err != nil {
			return false, err
		}
	}

	job, attempts, err := loadReadyCrossSpaceSyncJob(ctx, tx, candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(endpoints) != 2 || endpoints[0].spaceID == endpoints[1].spaceID {
		return finishCrossSpaceSync(ctx, transaction, job, crossSpaceSyncSkipped, "endpoint_unavailable", 0)
	}
	var relationState string
	err = tx.QueryRowContext(ctx, `SELECT state FROM cross_space_relations WHERE (tenant_id, id) = ($1, $2) FOR SHARE`,
		job.TenantID, job.RelationID).Scan(&relationState)
	if err != nil {
		return false, err
	}
	if relationState != crossSpaceRelationActive {
		return finishCrossSpaceSync(ctx, transaction, job, crossSpaceSyncSkipped, "relation_unavailable", 0)
	}
	return s.runCrossSpaceSyncJob(ctx, transaction, job, attempts)
}

func loadReadyCrossSpaceSyncJob(ctx context.Context, tx *sql.Tx, candidate crossSpaceSyncJob) (crossSpaceSyncJob, int, error) {
	job := candidate
	var attempts int
	var rawFieldIDs, rawNodeSync []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(source_event_id,''), COALESCE(target_event_id,''), relation_id, direction, grant_revision, rule_revision,
		source_definition_revision, target_definition_revision, edge_id,
		source_record_id, source_revision, target_record_id, target_revision, to_jsonb(field_ids), workflow_rule_id,
		target_node_id, target_node_attempt, node_sync, attempts
		FROM cross_space_sync_jobs WHERE (tenant_id, id, source_project_id, target_project_id) = ($1, $2, $3, $4)
		AND status = 'pending' AND next_attempt_at <= now() FOR UPDATE SKIP LOCKED`,
		job.TenantID, job.ID, job.SourceProjectID, job.TargetProjectID).Scan(&job.SourceEventID, &job.TargetEventID, &job.RelationID, &job.Direction,
		&job.GrantRevision, &job.RuleRevision, &job.SourceDefinitionRevision, &job.TargetDefinitionRevision, &job.EdgeID,
		&job.SourceRecordID, &job.SourceRevision, &job.TargetRecordID,
		&job.TargetRevision, &rawFieldIDs, &job.WorkflowRuleID, &job.TargetNodeID, &job.TargetNodeAttempt, &rawNodeSync, &attempts)
	if err != nil {
		return job, 0, err
	}
	if len(rawNodeSync) != 0 {
		if err := json.Unmarshal(rawNodeSync, &job.NodeSync); err != nil {
			return job, 0, err
		}
	}
	return job, attempts, json.Unmarshal(rawFieldIDs, &job.FieldIDs)
}

func (s *Service) runCrossSpaceSyncJob(ctx context.Context, transaction *platformdb.ManagedTx, job crossSpaceSyncJob, attempts int) (bool, error) {
	tx := transaction.Tx
	crossedRecovery, err := s.collaborators.Worker.RecoveredSinceEnqueue(ctx, tx, job)
	if err != nil {
		return false, err
	}
	if crossedRecovery {
		return finishCrossSpaceSync(ctx, transaction, job, crossSpaceSyncSkipped, "work_item_recovered_since_event", 0)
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
	if applyErr == nil && status != crossSpaceSyncSucceeded && status != crossSpaceSyncSkipped && status != crossSpaceSyncFailed {
		applyErr = errors.New("invalid cross-space sync job outcome")
	}
	if applyErr != nil || status != crossSpaceSyncSucceeded {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT cross_space_sync_apply`); err != nil {
			return false, errors.Join(applyErr, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT cross_space_sync_apply`); err != nil {
		return false, errors.Join(applyErr, err)
	}
	delaySeconds := 0
	if applyErr != nil {
		status, code = crossSpaceSyncFailed, "attempts_exhausted"
		if attempts+1 < crossSpaceSyncAttempts {
			status, code, delaySeconds = crossSpaceSyncPending, "retryable_error", 1<<attempts
		}
	}
	worked, err := finishCrossSpaceSync(ctx, transaction, job, status, code, delaySeconds)
	if applyErr != nil {
		return worked, errors.Join(fmt.Errorf("apply cross-space sync job: %w", applyErr), err)
	}
	return worked, err
}

func finishCrossSpaceSync(ctx context.Context, transaction *platformdb.ManagedTx, job crossSpaceSyncJob, status, code string, delaySeconds int) (bool, error) {
	_, err := transaction.Tx.ExecContext(ctx, `UPDATE cross_space_sync_jobs
		SET status = $3, code = $4, attempts = attempts + 1, updated_at = clock_timestamp(),
			next_attempt_at = CASE WHEN $3 = 'pending' THEN clock_timestamp() + $5::integer * interval '1 second' ELSE next_attempt_at END,
			finished_at = CASE WHEN $3 = 'pending' THEN NULL ELSE clock_timestamp() END
		WHERE (tenant_id, id) = ($1, $2)`, job.TenantID, job.ID, status, code, delaySeconds)
	if err != nil {
		return false, err
	}
	if err := transaction.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
