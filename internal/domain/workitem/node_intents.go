package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

const (
	nodeIntentWorkerCandidateLimit = 16
	maxNodeIntentFailures          = 10
)

// Gate codes that keep a claimed intent pending: the member's command stays
// valid but waits for a predecessor, rendezvous, or completion requirement.
var pendingNodeIntentCodes = map[string]bool{
	"task_predecessors_incomplete":                     true,
	"task_predecessors_incomplete_for_finish":          true,
	"plan_activity_predecessors_incomplete_for_start":  true,
	"plan_activity_predecessors_incomplete_for_finish": true,
	"cross_space_flow_prerequisite_unmet":              true,
	"plan_deliverable_incomplete":                      true,
	"plan_deliverable_conclusion_unmet":                true,
	"review_issues_open":                               true,
	"node_work_time_required":                          true,
	"transition_required_field":                        true,
	"node_intent_waiting_for_conclusion":               true,
	"node_intent_waiting_for_countersignatures":        true,
	"node_values_requires_completion":                  true,
	"node_role_unassigned":                             true,
	"node_assignee_unassigned":                         true,
	"node_intent_competing_finalizers":                 true,
	"node_overall_conclusion_required":                 true,
}

var errNodeIntentScopeBusy = errors.New("node intent worker scope is locked")

// WithdrawRecordNodeIntent revokes one of the caller's pending node intents
// and clears its queued payload.
func (s *Service) WithdrawRecordNodeIntent(ctx context.Context, actor Actor, projectID, id string) (RecordNodeIntentReceipt, error) {
	if actor.IsApplication() {
		return RecordNodeIntentReceipt{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(id) {
		return RecordNodeIntentReceipt{}, invalid("invalid_identifier", "节点提交标识无效")
	}
	if s.commands.AuthorizeNodeIntentWithdrawal == nil {
		return RecordNodeIntentReceipt{}, errRecordCommandEngineMissing
	}
	var receipt RecordNodeIntentReceipt
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := s.commands.AuthorizeNodeIntentWithdrawal(ctx, tx, actor, projectID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT id::text,accepted_at,expires_at FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4) FOR UPDATE`, actor.TenantID(), projectID, id, actor.MemberID()).
			Scan(&receipt.ID, &receipt.AcceptedAt, &receipt.ExpiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("node_intent_not_found", "节点提交不存在或无法访问")
		}
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE record_node_intents
        SET state='revoked',next_attempt_at=NULL,finished_at=clock_timestamp(),diagnostic_code='withdrawn'
        WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`, actor.TenantID(), projectID, id)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 0 {
			return clearNodeIntentPayload(ctx, tx, workitemkit.NodeIntentClaim{TenantID: actor.TenantID(), ProjectID: projectID, ID: id})
		}
		return nil
	})
	if err != nil {
		return RecordNodeIntentReceipt{}, err
	}
	return receipt, nil
}

// RunNextRecordNodeIntent executes at most one due member node intent. The
// worker never borrows a worker or admin identity: the claimed row names a
// pending member command, and that member's current same-transaction
// authority and exact durable admission fences are still required.
func (s *Service) RunNextRecordNodeIntent(ctx context.Context) (bool, error) {
	if s.commands.ClaimNodeIntentAuthority == nil {
		return false, errRecordCommandEngineMissing
	}
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT tenant_id,project_id,id::text,actor_member_id FROM record_node_intents
        WHERE state='pending' AND next_attempt_at <= statement_timestamp()
        ORDER BY next_attempt_at,tenant_id,project_id,id LIMIT $1`, nodeIntentWorkerCandidateLimit)
	candidates, err := scanRows(rows, err, func(row scanner) (workitemkit.NodeIntentClaim, error) {
		var candidate workitemkit.NodeIntentClaim
		err := row.Scan(&candidate.TenantID, &candidate.ProjectID, &candidate.ID, &candidate.MemberID)
		return candidate, err
	})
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

func (s *Service) consumeNodeIntent(ctx context.Context, candidate workitemkit.NodeIntentClaim) (bool, error) {
	var processed bool
	var runErr error
	err := s.tx.WithTx(ctx, nil, func(tx *sql.Tx) error {
		if err := lockNodeIntentWorkerScopes(ctx, tx, candidate); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errNodeIntentScopeBusy
			}
			return err
		}
		authority, memberError := s.commands.ClaimNodeIntentAuthority(ctx, tx, candidate)
		if memberError != nil && !nodeIntentDomainError(memberError) {
			return memberError
		}
		job := workitemkit.NodeIntentJob{NodeIntentClaim: candidate}
		err := tx.QueryRowContext(ctx, `SELECT operation,project_config_revision,member_fence,item_count,failures,
            expires_at <= clock_timestamp()
        FROM record_node_intents
        WHERE (tenant_id,project_id,id,actor_member_id)=($1,$2,$3,$4)
            AND state='pending' AND next_attempt_at <= statement_timestamp()
        FOR UPDATE`, candidate.TenantID, candidate.ProjectID, candidate.ID, candidate.MemberID).
			Scan(&job.Operation, &job.ProjectRevision, &job.MemberFence, &job.ItemCount, &job.Failures, &job.Expired)
		if errors.Is(err, sql.ErrNoRows) {
			return errNodeIntentScopeBusy
		}
		if err != nil {
			return err
		}

		var state, code string
		switch {
		case job.Expired:
			state, code = "expired", "intent_expired"
		case memberError != nil || authority.ProjectRevision != job.ProjectRevision || !bytes.Equal(authority.MemberFence[:], job.MemberFence):
			state, code = "revoked", "intent_authority_changed"
		default:
			state, code, runErr = applyClaimedNodeIntent(ctx, tx, authority, job)
			if state == "" {
				return runErr
			}
		}
		if err := persistNodeIntentOutcome(ctx, tx, job, state, code, runErr != nil); err != nil {
			return errors.Join(runErr, err)
		}
		processed = true
		return nil
	})
	if errors.Is(err, errNodeIntentScopeBusy) {
		return false, nil
	}
	if err != nil {
		if processed {
			// The outcome was persisted but the commit failed.
			return false, errors.Join(runErr, err)
		}
		return false, err
	}
	if runErr != nil {
		return true, fmt.Errorf("node intent technical failure: %w", runErr)
	}
	return true, nil
}

func lockNodeIntentWorkerScopes(ctx context.Context, tx *sql.Tx, candidate workitemkit.NodeIntentClaim) error {
	// The candidate list holds no locks. Acquire tenant then project before
	// re-reading the member grant and claiming the exact due intent.
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR SHARE SKIP LOCKED`, candidate.TenantID).Scan(&id); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE SKIP LOCKED`,
		candidate.TenantID, candidate.ProjectID).Scan(&id)
}

func applyClaimedNodeIntent(ctx context.Context, tx *sql.Tx, authority workitemkit.NodeIntentAuthority,
	job workitemkit.NodeIntentJob,
) (state, code string, technical error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT apply_node_intent`); err != nil {
		return "", "", err
	}
	runErr := errors.New("node intent has no authority executor")
	if authority.Execute != nil {
		runErr = authority.Execute(ctx, job)
	}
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
	var problem *errs.Error
	if errors.As(runErr, &problem) && nodeIntentDomainError(problem) {
		if pendingNodeIntentCodes[problem.Code] {
			return "pending", problem.Code, nil
		}
		return "revoked", problem.Code, nil
	}
	if job.Failures+1 >= maxNodeIntentFailures {
		return "blocked", "intent_technical_failure_limit", runErr
	}
	return "pending", "intent_technical_failure", runErr
}

func nodeIntentDomainError(err error) bool {
	var problem *errs.Error
	return errors.As(err, &problem) && (problem.Status >= 400 && problem.Status < 500)
}

// persistNodeIntentOutcome finishes or reschedules one claimed pending intent
// and clears the payload of finished intents.
func persistNodeIntentOutcome(ctx context.Context, tx *sql.Tx, job workitemkit.NodeIntentJob, state, diagnostic string,
	technical bool,
) error {
	failures := 0
	delay := 30
	if technical {
		failures = job.Failures + 1
		delay = min(120, 1<<min(failures, 7))
	}
	result, err := tx.ExecContext(ctx, `UPDATE record_node_intents
        SET state=$4, diagnostic_code=NULLIF($5,''), failures=$6,
            next_attempt_at=CASE WHEN $4='pending' THEN LEAST(expires_at,clock_timestamp()+make_interval(secs=>$7)) END,
            finished_at=CASE WHEN $4<>'pending' THEN clock_timestamp() END
        WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`,
		job.TenantID, job.ProjectID, job.ID, state, diagnostic, failures, delay)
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
		return clearNodeIntentPayload(ctx, tx, job.NodeIntentClaim)
	}
	return nil
}

func clearNodeIntentPayload(ctx context.Context, tx *sql.Tx, claim workitemkit.NodeIntentClaim) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_node_intent_items
        WHERE (tenant_id,project_id,intent_id)=($1,$2,$3)`, claim.TenantID, claim.ProjectID, claim.ID)
	return err
}
