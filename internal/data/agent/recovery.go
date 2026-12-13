package agent

import (
	"context"
	"database/sql"
	"errors"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

// The Run is locked first. Never retire a successor by job key alone.
func (s *Service) retireAttempt(ctx context.Context, tx *sql.Tx, tenant string, r agentbiz.Run, reason string) error {
	lease := jobs.Lease{Key: runLeaseKey(tenant, r.ProjectID, r.ID)}
	err := tx.QueryRowContext(ctx, `UPDATE agent_attempts SET released_at=clock_timestamp(),
		release_reason=$5,token_digest=NULL,token_expires_at=NULL
		WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4 AND released_at IS NULL
		RETURNING lease_token`, tenant, r.ProjectID, r.ID, r.Attempt, reason).Scan(&lease.Token)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = s.leases.RetireTx(ctx, tx, &lease)
	if errors.Is(err, jobs.ErrLeaseLost) {
		return nil
	}
	return err
}

func (s *Service) loseAttempt(ctx context.Context, tx *sql.Tx, tenant string, r agentbiz.Run, reason string) error {
	to := "cancelled"
	switch reason {
	case "deadline_exceeded", "queue_expired":
		to = "failed"
	case "prepare_timeout", "lease_lost", "abandoned":
		// After Start the local process may have produced external effects.
		// Never dispatch it again without an explicit recovery decision.
		to = "suspended"
		if r.Status == "claimed" {
			var lost int
			err := tx.QueryRowContext(ctx, `UPDATE agent_runs SET lost_claims=lost_claims+1
				WHERE tenant_id=$1 AND project_id=$2 AND id=$3 RETURNING lost_claims`,
				tenant, r.ProjectID, r.ID).Scan(&lost)
			if err != nil {
				return err
			}
			if lost >= 3 {
				to, reason = "failed", "claim_exhausted"
			} else {
				to = "queued"
				_, err = tx.ExecContext(ctx, `UPDATE agent_runs SET ready_at=clock_timestamp()+$4 * interval '1 microsecond'
					WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
					tenant, r.ProjectID, r.ID, jobs.RetryDelay(lost-1).Microseconds())
				if err != nil {
					return err
				}
			}
		}
	}
	_, err := s.transitionTx(ctx, tx, tenant, r, to, reason)
	return err
}

// Rotation cancels just the old instance's live attempts. Revocation also
// withdraws queued and paused work. The runtime row is already locked.
func (s *Service) cancelRuntimeRuns(ctx context.Context, tx *sql.Tx, tenant, runtime string, revoke bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,id,status,revision,attempt FROM agent_runs
		WHERE tenant_id=$1 AND runtime_id=$2 AND ended_at IS NULL
		AND ($3 OR status IN ('claimed','running')) ORDER BY id FOR UPDATE`, tenant, runtime, revoke)
	if err != nil {
		return err
	}
	runs, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (agentbiz.Run, error) {
		var r agentbiz.Run
		err := row.Scan(&r.ProjectID, &r.ID, &r.Status, &r.Revision, &r.Attempt)
		return r, err
	})
	if err != nil {
		return err
	}
	reason := "runtime_rotated"
	if revoke {
		reason = "runtime_revoked"
	}
	for _, r := range runs {
		if _, err = s.transitionTx(ctx, tx, tenant, r, "cancelled", reason); err != nil {
			return err
		}
	}
	return nil
}

const expiryFrom = ` FROM agent_runs r JOIN agent_runtimes d
	ON (d.tenant_id,d.id)=(r.tenant_id,r.runtime_id)
	LEFT JOIN agent_attempts a ON (a.tenant_id,a.project_id,a.run_id,a.attempt)=(r.tenant_id,r.project_id,r.id,r.attempt)
	LEFT JOIN background_job_leases j ON (j.queue_kind,j.tenant_id,j.scope_id,j.job_key,j.lease_token)
		=('agent_run',r.tenant_id,r.project_id,r.id::text,a.lease_token)
	WHERE r.ended_at IS NULL `

const expiryReason = `CASE
	WHEN d.revoked_at IS NOT NULL OR d.expires_at<=statement_timestamp() THEN 'runtime_revoked'
	WHEN r.deadline_at<=statement_timestamp() THEN 'deadline_exceeded'
	WHEN r.attempt=0 AND r.queue_expires_at<=statement_timestamp() THEN 'queue_expired'
	WHEN r.status='claimed' AND a.claimed_at<=statement_timestamp()-interval '90 seconds' THEN 'prepare_timeout'
	WHEN r.status IN ('claimed','running') AND (j.leased_until IS NULL OR j.leased_until<=statement_timestamp()) THEN 'lease_lost'
	ELSE '' END`

// CleanupExpiredAgentRuns also runs when no daemon is connected. Re-read the
// lease after locking each Run so a concurrent renewal wins if it committed.
func (s *Service) CleanupExpiredAgentRuns(ctx context.Context) (int64, error) {
	var count int64
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT r.tenant_id,r.project_id,r.id,r.status,r.revision,r.attempt`+
			expiryFrom+` AND `+expiryReason+`<>'' ORDER BY r.id LIMIT 32 FOR UPDATE OF r SKIP LOCKED`)
		if err != nil {
			return err
		}
		type item struct {
			tenant string
			agentbiz.Run
		}
		batch, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (item, error) {
			var i item
			err := row.Scan(&i.tenant, &i.ProjectID, &i.ID, &i.Status, &i.Revision, &i.Attempt)
			return i, err
		})
		if err != nil {
			return err
		}
		for _, i := range batch {
			var reason string
			err = tx.QueryRowContext(ctx, `SELECT `+expiryReason+expiryFrom+` AND (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, i.tenant, i.ProjectID, i.ID).Scan(&reason)
			if err != nil {
				return err
			}
			if reason != "" {
				if err = s.loseAttempt(ctx, tx, i.tenant, i.Run, reason); err != nil {
					return err
				}
				count++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
