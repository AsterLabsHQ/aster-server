package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	nodeIntentWorkerCandidateLimit = 16
	maxNodeIntentFailures          = 10
)

type nodeIntentCoordinate struct {
	tenantID, projectID, id, memberID string
}

type nodeIntentJob struct {
	nodeIntentCoordinate
	operation           string
	projectRevision     int64
	memberFence         []byte
	itemCount, failures int
	expired             bool
}

type nodeIntentItem struct {
	recordID, nodeID string
	attempt          int
	fence            []byte
	input            RecordNodeActionInput
}

// RunNextRecordNodeIntent never borrows a worker/admin Principal. The row
// identifies a pending member command; current same-transaction member
// authority and its exact durable admission fences are still required.
func (s *Store) RunNextRecordNodeIntent(ctx context.Context) (bool, error) {
	ctx = s.withNotificationWriter(ctx)
	candidates, err := queryRows(ctx, s.db, func(row scanner) (nodeIntentCoordinate, error) {
		var candidate nodeIntentCoordinate
		err := row.Scan(&candidate.tenantID, &candidate.projectID, &candidate.id, &candidate.memberID)
		return candidate, err
	}, `SELECT tenant_id,project_id,id::text,actor_member_id FROM record_node_intents
        WHERE state='pending' AND next_attempt_at <= statement_timestamp()
        ORDER BY next_attempt_at,tenant_id,project_id,id LIMIT $1`, nodeIntentWorkerCandidateLimit)
	if err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		processed, err := s.consumeNodeIntent(ctx, candidate)
		if err != nil || processed {
			return processed, err
		}
	}
	return false, nil
}

func (s *Store) consumeNodeIntent(ctx context.Context, candidate nodeIntentCoordinate) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := lockNodeIntentWorkerScopes(ctx, tx, candidate); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	actor := Principal{TenantID: candidate.tenantID, MemberID: candidate.memberID, RequestID: candidate.id}
	access, revision, memberError := loadNodeActionMemberAccess(ctx, tx, actor, candidate.projectID)
	var memberFence [32]byte
	if memberError == nil {
		memberFence, memberError = access.nodeIntentMemberFence(ctx)
	}
	if memberError != nil && !nodeIntentDomainError(memberError) {
		return false, memberError
	}
	job := nodeIntentJob{nodeIntentCoordinate: candidate}
	err = tx.QueryRowContext(ctx, `SELECT operation,project_config_revision,member_fence,item_count,failures,
            expires_at <= clock_timestamp()
        FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4)
            AND state='pending' AND next_attempt_at <= statement_timestamp()
        FOR UPDATE`, candidate.tenantID, candidate.projectID, candidate.id, candidate.memberID).
		Scan(&job.operation, &job.projectRevision, &job.memberFence, &job.itemCount, &job.failures, &job.expired)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var state, code string
	var runErr error
	switch {
	case job.expired:
		state, code = "expired", "intent_expired"
	case memberError != nil || revision != job.projectRevision || !bytes.Equal(memberFence[:], job.memberFence):
		state, code = "revoked", "intent_authority_changed"
	default:
		state, code, runErr = applyClaimedNodeIntent(ctx, access, job)
		if state == "" {
			return false, runErr
		}
	}
	if err := persistNodeIntentOutcome(ctx, tx, job, state, code, runErr != nil); err != nil {
		return false, errors.Join(runErr, err)
	}
	if err := tx.Commit(); err != nil {
		return false, errors.Join(runErr, err)
	}
	if runErr != nil {
		return true, fmt.Errorf("node intent technical failure: %w", runErr)
	}
	return true, nil
}

func lockNodeIntentWorkerScopes(ctx context.Context, tx *sql.Tx, candidate nodeIntentCoordinate) error {
	// The candidate list holds no locks. Acquire tenant then project before
	// re-reading the member grant and claiming the exact due intent.
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR SHARE SKIP LOCKED`, candidate.tenantID).Scan(&id); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE SKIP LOCKED`,
		candidate.tenantID, candidate.projectID).Scan(&id)
}

func applyClaimedNodeIntent(ctx context.Context, access recordAccess, job nodeIntentJob) (state, code string, technical error) {
	tx := access.tx
	if _, err := tx.ExecContext(ctx, `SAVEPOINT apply_node_intent`); err != nil {
		return "", "", err
	}
	runErr := executeClaimedNodeIntent(ctx, access, job)
	if runErr != nil {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT apply_node_intent`); err != nil {
			return "", "", errors.Join(runErr, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT apply_node_intent`); err != nil {
		return "", "", errors.Join(runErr, err)
	}
	if runErr == nil {
		return "applied", "", nil
	}
	var problem *Error
	if errors.As(runErr, &problem) && nodeIntentDomainError(problem) {
		switch problem.Code {
		case "task_predecessors_incomplete", "task_predecessors_incomplete_for_finish",
			"plan_activity_predecessors_incomplete_for_start", "plan_activity_predecessors_incomplete_for_finish",
			crossSpaceFlowPrerequisiteUnmetCode, "plan_deliverable_incomplete", planDeliverableConclusionUnmetCode,
			reviewIssuesOpenCode, recordNodeWorkTimeRequiredCode, "transition_required_field",
			"node_intent_waiting_for_conclusion", "node_intent_waiting_for_countersignatures",
			"node_values_requires_completion", "node_role_unassigned", "node_assignee_unassigned",
			"node_intent_competing_finalizers", "node_overall_conclusion_required":
			return "pending", problem.Code, nil
		default:
			return "revoked", problem.Code, nil
		}
	}
	if job.failures+1 >= maxNodeIntentFailures {
		return "blocked", "intent_technical_failure_limit", runErr
	}
	return "pending", "intent_technical_failure", runErr
}

func executeClaimedNodeIntent(ctx context.Context, access recordAccess, job nodeIntentJob) error {
	if access.tx == nil || access.actor.TenantID != job.tenantID || access.actor.MemberID != job.memberID || access.projectID != job.projectID {
		return errors.New("node intent does not match its transaction authority")
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (nodeIntentItem, error) {
		var item nodeIntentItem
		var raw []byte
		if err := row.Scan(&item.recordID, &item.nodeID, &item.attempt, &item.fence, &raw); err != nil {
			return nodeIntentItem{}, err
		}
		err := json.Unmarshal(raw, &item.input)
		return item, err
	}, `SELECT record_id::text,node_id,attempt,authorization_fence,input FROM record_node_intent_items
        WHERE (tenant_id,project_id,intent_id)=($1,$2,$3) ORDER BY record_id`, job.tenantID, job.projectID, job.id)
	if err != nil {
		return err
	}
	if len(items) != job.itemCount || len(items) == 0 {
		return errors.New("node intent has incomplete item scope")
	}
	attachments := make(map[string]string)
	// Preview all items against the project's initial state. No gate may
	// observe writes from another item during this validation.
	for _, item := range items {
		prepared, err := prepareNodeIntentItem(ctx, access, job, item)
		if err != nil {
			return err
		}
		if err := prepared.access.previewPreparedRecordNodeAction(ctx, prepared.action, attachments); err != nil {
			return err
		}
	}
	// Replay native mutation on fresh facts under the same project lock;
	// reconciliation may have advanced a later work item's private row CAS.
	for _, item := range items {
		prepared, err := prepareNodeIntentItem(ctx, access, job, item)
		if err != nil {
			return err
		}
		if _, err := prepared.action.apply(ctx, prepared.access); err != nil {
			return err
		}
		for _, consent := range prepared.consumed {
			if err := persistNodeIntentOutcome(ctx, access.tx, consent, "applied", "", false); err != nil {
				return err
			}
		}
	}
	return nil
}

func nodeIntentDomainError(err error) bool {
	var problem *Error
	return errors.As(err, &problem) && (problem.Status >= 400 && problem.Status < 500)
}

func persistNodeIntentOutcome(ctx context.Context, tx *sql.Tx, job nodeIntentJob, state, diagnostic string,
	technical bool,
) error {
	failures := 0
	delay := 30
	if technical {
		failures = job.failures + 1
		delay = min(120, 1<<min(failures, 7))
	}
	result, err := tx.ExecContext(ctx, `UPDATE record_node_intents
        SET state=$4, diagnostic_code=NULLIF($5,''), failures=$6,
            next_attempt_at=CASE WHEN $4='pending' THEN LEAST(expires_at,clock_timestamp()+make_interval(secs=>$7)) END,
            finished_at=CASE WHEN $4<>'pending' THEN clock_timestamp() END
        WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`,
		job.tenantID, job.projectID, job.id, state, diagnostic, failures, delay)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return errors.New("node intent lost its claimed row")
	}
	if state != "pending" {
		return clearNodeIntentPayload(ctx, tx, job.nodeIntentCoordinate)
	}
	return nil
}
