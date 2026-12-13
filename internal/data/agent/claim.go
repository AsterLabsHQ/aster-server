package agent

import (
	"context"
	"database/sql"
	"errors"
	"time"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

func runLeaseKey(tenant, project, id string) jobs.Key {
	return jobs.Key{Queue: "agent_run", TenantID: tenant, ScopeID: project, ID: id}
}

func preparation(live executionLock, until time.Time) *agentbiz.ClaimResult {
	r, c := live.Run, live.Config
	var resume *agentbiz.ResumeInfo
	if live.resume != nil {
		resume = &agentbiz.ResumeInfo{QuestionSeq: live.resume.QuestionSeq, AnswerSeq: live.resume.AnswerSeq}
	}
	return &agentbiz.ClaimResult{Resume: resume, AttemptRef: agentbiz.AttemptRef{ProjectID: r.ProjectID, RunID: r.ID, Attempt: r.Attempt},
		ConfigVersion: c.Version, ConfigDigest: c.Digest, Profile: c.Profile, Skills: c.Skills,
		LeaseUntil: until.UTC(), DeadlineAt: live.Deadline.UTC()}
}

// Each candidate has a separate transaction. Never carry a Run lock back to
// member authorization, even when a full or locked queue head is skipped.
func (s *Service) Claim(ctx context.Context, cmd agentbiz.RuntimeCommand, in agentbiz.ClaimInput) (*agentbiz.ClaimResult, error) {
	if !validRuntimeUUID(in.ClaimKey) || cmd.IdempotencyKey != in.ClaimKey {
		return nil, errs.Invalid("invalid_claim_key", "领取键必须为 UUID 且与幂等键一致")
	}
	tenant, runtime := cmd.Subject.TenantID(), cmd.Subject.RuntimeID()
	skipped := []string{}
	for len(skipped) < 8 {
		var result *agentbiz.ClaimResult
		var skip string
		var stale bool
		err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			if err := validateRuntimeCommand(tx, cmd, "agent_runtime.claim"); err != nil {
				return err
			}
			// Serialize only retries of this key. There is no receipt for an empty poll.
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
				"agent_claim:"+tenant+":"+runtime+":"+in.ClaimKey); err != nil {
				return err
			}
			var ref agentbiz.AttemptRef
			err := tx.QueryRowContext(ctx, `SELECT project_id,run_id,attempt FROM agent_attempts
				WHERE tenant_id=$1 AND runtime_id=$2 AND claim_key=$3`, tenant, runtime, in.ClaimKey).
				Scan(&ref.ProjectID, &ref.RunID, &ref.Attempt)
			if err == nil {
				a, err := s.lockAttempt(ctx, tx, cmd, ref)
				if errs.HasCode(err, "attempt_not_found") {
					stale = true
					return nil
				}
				if err != nil {
					return err
				}
				stale = a.released || a.loss != ""
				if !stale {
					result = preparation(a.executionLock, a.lease.LeasedUntil)
				}
				if !a.released && a.loss != "" {
					return s.loseAttempt(ctx, tx, tenant, a.Run, a.loss)
				}
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}

			// Discovery only. Recheck capabilities, ownership and capacity under lock.
			err = tx.QueryRowContext(ctx, `SELECT r.project_id,r.id FROM agent_runs r
				JOIN agent_runtimes d ON (d.tenant_id,d.id)=(r.tenant_id,r.runtime_id)
				JOIN agent_configs c ON (c.tenant_id,c.agent_id,c.version)=(r.tenant_id,r.agent_id,r.config_version)
				JOIN agents a ON (a.tenant_id,a.agent_id)=(r.tenant_id,r.agent_id)
				WHERE r.tenant_id=$1 AND r.runtime_id=$2 AND r.status='queued' AND r.ready_at<=clock_timestamp()
				AND r.id::text<>ALL($3::text[]) AND d.capabilities->'profiles' ? c.profile
				AND d.capabilities->'models' ? c.model AND d.capabilities->'tools' @> (c.mcp->'tools')
				AND (SELECT count(*) FROM agent_runs b WHERE b.tenant_id=r.tenant_id AND b.agent_id=r.agent_id
					AND b.status IN ('claimed','running'))<a.max_parallel
				AND NOT EXISTS(SELECT 1 FROM agent_attempts p WHERE (p.tenant_id,p.project_id,p.run_id)=(r.tenant_id,r.project_id,r.id)
					AND p.started_at IS NOT NULL AND p.stopped_at IS NULL)
				ORDER BY r.ready_at,r.id LIMIT 1`, tenant, runtime, skipped).Scan(&ref.ProjectID, &ref.RunID)
			if errors.Is(err, sql.ErrNoRows) {
				_, err = s.lockBinding(ctx, tx, cmd, true)
				return err
			}
			if err != nil {
				return err
			}
			live, err := s.lockExecution(ctx, tx, cmd, ref)
			if errors.Is(err, sql.ErrNoRows) {
				skip = ref.RunID
				return nil
			}
			if err != nil {
				return err
			}
			if live.Denied {
				skip = ref.RunID
				return s.loseAttempt(ctx, tx, tenant, live.Run, "access_revoked")
			}
			if !live.capable {
				skip = ref.RunID
				return nil
			}
			// At READ COMMITTED this statement sees the previous holder of
			// the tenant limit lock commit, including other replicas' claims.
			var tenantRoom, agentRoom bool
			err = tx.QueryRowContext(ctx, `SELECT count(*)<$3, count(*) FILTER (WHERE agent_id=$2)<$4
				FROM agent_runs WHERE tenant_id=$1 AND status IN ('claimed','running')`,
				tenant, live.Run.AgentID, live.limits.MaxParallel, live.Config.MaxParallel).Scan(&tenantRoom, &agentRoom)
			if err != nil || !tenantRoom {
				return err
			}
			if agentRoom {
				result, err = s.admit(ctx, tx, cmd, live)
			}
			if result == nil {
				skip = ref.RunID
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		if stale {
			return nil, errs.Conflict("stale_claim", "原领取已失效，请使用新键")
		}
		if skip == "" {
			return result, nil
		}
		skipped = append(skipped, skip)
	}
	return nil, nil
}

func (s *Service) admit(ctx context.Context, tx *sql.Tx, cmd agentbiz.RuntimeCommand, live executionLock) (*agentbiz.ClaimResult, error) {
	tenant := cmd.Subject.TenantID()
	r := live.Run
	var claimed, queueExpiry time.Time
	var seconds int
	err := tx.QueryRowContext(ctx, `SELECT clock_timestamp(),queue_expires_at,LEAST(max_seconds,$4)
		FROM agent_runs WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, r.ProjectID, r.ID,
		min(live.limits.MaxSeconds, live.Config.MaxSeconds)).Scan(&claimed, &queueExpiry, &seconds)
	if err != nil {
		return nil, err
	}
	if live.Deadline.IsZero() {
		live.Deadline = claimed.Add(time.Duration(seconds) * time.Second)
	}
	lease, err := s.leases.ClaimTx(ctx, tx, runLeaseKey(tenant, r.ProjectID, r.ID), live.Deadline)
	if err != nil {
		return nil, err
	}
	// A nil lease can mean either contention or expiry. The deadline may
	// also have passed while the jobs UPSERT waited for its row lock.
	var now, expires, seen time.Time
	err = tx.QueryRowContext(ctx, `SELECT clock_timestamp(),expires_at,last_seen_at FROM agent_runtimes
		WHERE tenant_id=$1 AND id=$2`, tenant, cmd.Subject.RuntimeID()).Scan(&now, &expires, &seen)
	if err != nil {
		return nil, err
	}
	if !now.Before(expires) {
		return nil, errs.Forbidden("runtime_revoked", "运行时凭据已失效")
	}
	if !now.Before(seen.Add(s.policy.OfflineAfter)) {
		return nil, errs.Conflict("runtime_offline", "请先发送机器心跳")
	}
	reason := ""
	if r.Attempt == 0 && !now.Before(queueExpiry) {
		reason = "queue_expired"
	} else if !now.Before(live.Deadline) {
		reason = "deadline_exceeded"
	}
	if reason != "" {
		if lease != nil {
			if err = s.leases.RetireTx(ctx, tx, lease); err != nil {
				return nil, err
			}
		}
		return nil, s.loseAttempt(ctx, tx, tenant, r, reason)
	}
	if lease == nil {
		return nil, nil
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_runs SET deadline_at=$4
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND deadline_at IS NULL`, tenant, r.ProjectID, r.ID, live.Deadline); err != nil {
		return nil, err
	}
	live.Run, err = s.transitionTx(ctx, tx, tenant, r, "claimed", "")
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_attempts
		(tenant_id,project_id,run_id,attempt,runtime_id,instance_id,key_epoch,claim_key,lease_token,claimed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, tenant, r.ProjectID, r.ID, live.Run.Attempt,
		cmd.Subject.RuntimeID(), cmd.InstanceID, cmd.KeyEpoch, cmd.IdempotencyKey, lease.Token, claimed)
	if err != nil {
		return nil, err
	}
	if err = s.leases.Fence(ctx, tx, lease); err != nil {
		return nil, err
	}
	return preparation(live, lease.LeasedUntil), nil
}
