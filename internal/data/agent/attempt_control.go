package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strconv"
	"time"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

const preparationLimit = 90 * time.Second

// The attempt records ownership. Only jobs owns the lease expiry.
type attemptLock struct {
	executionLock
	ref            agentbiz.AttemptRef
	lease          jobs.Lease
	claimedAt      time.Time
	runtimeExpires time.Time
	released       bool
	heartbeatSeq   int64
	tokenEpoch     int64
	tokenDigest    []byte
	tokenExpires   *time.Time
	now            time.Time
	loss           string
	resultCode     string
	resultSeq      int64
}

func (a *attemptLock) status() agentbiz.AttemptStatus {
	status := agentbiz.AttemptStatus{AttemptRef: a.ref, TokenEpoch: a.tokenEpoch, ResultCode: a.resultCode, ResultSeq: a.resultSeq}
	if a.released || a.loss != "" {
		// Do not expose the state or timing of a successor attempt.
		status.Status, status.Stop = "released", true
		return status
	}
	status.Status = a.Run.Status
	until, deadline := a.lease.LeasedUntil, a.Deadline
	status.LeaseUntil, status.DeadlineAt = &until, &deadline
	return status
}

func (a *attemptLock) lossReason(leaseLost bool) string {
	switch {
	case !a.Deadline.IsZero() && !a.now.Before(a.Deadline):
		return "deadline_exceeded"
	case a.Denied || a.Deadline.IsZero() || !a.now.Before(a.runtimeExpires):
		return "access_revoked"
	case a.Run.Status == "claimed" && !a.now.Before(a.claimedAt.Add(preparationLimit)):
		return "prepare_timeout"
	case leaseLost || !a.now.Before(a.lease.LeasedUntil):
		return "lease_lost"
	}
	return ""
}

// Lock in the same order for both D and R. In particular, a caller presenting
// an old attempt must never trigger recovery of a newer owner's lease.
func (s *Service) lockAttempt(ctx context.Context, tx *sql.Tx, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef) (*attemptLock, error) {
	absent := errs.Concealed("attempt_not_found", "执行代次不存在或无法访问")
	live, err := s.lockExecution(ctx, tx, cmd, ref)
	if errs.HasCode(err, "agent_run_not_found") {
		return nil, absent
	}
	if err != nil {
		return nil, err
	}
	tenantID := cmd.Subject.TenantID()
	a := &attemptLock{executionLock: live, ref: ref}
	a.lease.Key = runLeaseKey(tenantID, ref.ProjectID, ref.RunID)
	// A credential may expire while waiting for the Run or lease lock.
	err = tx.QueryRowContext(ctx, `SELECT a.lease_token,a.claimed_at,a.released_at IS NOT NULL,a.heartbeat_seq,
		a.token_epoch,a.token_digest,a.token_expires_at,d.expires_at,COALESCE(a.result_code,''),COALESCE(a.result_seq,0)
		FROM agent_attempts a
		JOIN agent_runtimes d ON (d.tenant_id,d.id)=(a.tenant_id,a.runtime_id)
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.run_id=$3 AND a.attempt=$4
		AND a.runtime_id=$5 AND a.instance_id=$6 AND a.key_epoch=$7 FOR UPDATE OF a`,
		tenantID, ref.ProjectID, ref.RunID, ref.Attempt, cmd.Subject.RuntimeID(), cmd.InstanceID, cmd.KeyEpoch).
		Scan(&a.lease.Token, &a.claimedAt, &a.released, &a.heartbeatSeq, &a.tokenEpoch,
			&a.tokenDigest, &a.tokenExpires, &a.runtimeExpires, &a.resultCode, &a.resultSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, absent
	}
	if err != nil {
		return nil, err
	}
	if a.released || live.Run.Attempt != ref.Attempt || (live.Run.Status != "claimed" && live.Run.Status != "running") {
		a.released = true
		return a, nil
	}
	err = s.leases.Fence(ctx, tx, &a.lease)
	lost := errors.Is(err, jobs.ErrLeaseLost)
	if err != nil && !lost {
		return nil, err
	}
	// Read the database clock after any wait on the lease row. A late
	// heartbeat is never allowed to revive an expired owner.
	if lost {
		err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&a.now)
	} else {
		k := a.lease.Key
		err = tx.QueryRowContext(ctx, `SELECT clock_timestamp(),leased_until FROM background_job_leases
			WHERE (queue_kind,tenant_id,scope_id,job_key,lease_token)=($1,$2,$3,$4,$5)`,
			k.Queue, k.TenantID, k.ScopeID, k.ID, a.lease.Token).Scan(&a.now, &a.lease.LeasedUntil)
	}
	if err != nil {
		return nil, err
	}
	a.lease.LeasedUntil, a.Deadline = a.lease.LeasedUntil.UTC(), a.Deadline.UTC()
	a.loss = a.lossReason(lost)
	return a, nil
}

func (s *Service) Inspect(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef) (agentbiz.AttemptStatus, error) {
	return s.controlAttempt(ctx, cmd, ref, nil)
}

// A nil operation only inspects the caller's own attempt. All paths persist
// a confirmed loss of authority before returning a stop signal or denial.
func (s *Service) controlAttempt(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, op func(*sql.Tx, *attemptLock) error) (agentbiz.AttemptStatus, error) {
	if err := validateAttemptRef(ref); err != nil {
		return agentbiz.AttemptStatus{}, err
	}
	permission := "agent_runtime.execute"
	if op == nil {
		permission = "agent_runtime.inspect"
	}
	var status agentbiz.AttemptStatus
	var denial error
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		denial = nil
		if err := validateRuntimeCommand(tx, cmd, permission); err != nil {
			return err
		}
		a, err := s.lockAttempt(ctx, tx, cmd, ref)
		if err != nil {
			return err
		}
		if op == nil {
			status = a.status()
			if !a.released && a.loss == "access_revoked" {
				return s.loseAttempt(ctx, tx, cmd.Subject.TenantID(), a.Run, a.loss)
			}
			return nil
		}
		lost := errs.Conflict("lease_lost", "执行代次已失去租约，请停止执行")
		if a.released {
			return lost
		}
		if a.loss == "" {
			// If a lease expires during the write, roll back even the
			// "running" event, then recover from the original state.
			next := *a
			err = platformdb.WithSavepoint(ctx, tx, func() error {
				err := op(tx, &next)
				expired := errors.Is(err, jobs.ErrLeaseLost)
				if err != nil && !expired {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&a.now); err != nil {
					return err
				}
				// Fence already holds the jobs row lock. Check the original
				// preparation window, but use the renewed expiry on success.
				a.lease.LeasedUntil = next.lease.LeasedUntil
				a.loss = a.lossReason(expired)
				if a.loss != "" {
					return platformdb.ErrRollbackSavepoint
				}
				return nil
			})
			if err != nil {
				return err
			}
			if a.loss == "" {
				status = next.status()
				return nil
			}
		}
		denial = lost
		if a.loss == "access_revoked" {
			denial = errs.Forbidden("access_revoked", "执行权限已失效，请停止执行")
		}
		return s.loseAttempt(ctx, tx, cmd.Subject.TenantID(), a.Run, a.loss)
	})
	if err != nil {
		return agentbiz.AttemptStatus{}, err
	}
	if denial != nil {
		return agentbiz.AttemptStatus{}, denial
	}
	return status, nil
}

func (s *Service) Renew(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, in agentbiz.RenewInput) (agentbiz.AttemptStatus, error) {
	if in.HeartbeatSeq < 1 {
		return agentbiz.AttemptStatus{}, errs.Invalid("invalid_heartbeat_seq", "心跳序号必须为正整数")
	}
	return s.controlAttempt(ctx, cmd, ref, func(tx *sql.Tx, a *attemptLock) error {
		if in.HeartbeatSeq <= a.heartbeatSeq {
			return nil
		}
		deadline := a.Deadline
		if limit := a.claimedAt.Add(preparationLimit); a.Run.Status == "claimed" && limit.Before(deadline) {
			deadline = limit
		}
		until, err := s.leases.RenewTx(ctx, tx, &a.lease, deadline)
		if err != nil {
			return err
		}
		a.lease.LeasedUntil = until.UTC()
		_, err = tx.ExecContext(ctx, `UPDATE agent_attempts SET heartbeat_seq=$5
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4`,
			cmd.Subject.TenantID(), ref.ProjectID, ref.RunID, ref.Attempt, in.HeartbeatSeq)
		return err
	})
}

func (s *Service) Start(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, in agentbiz.StartInput) (agentbiz.Execution, error) {
	return s.issueRunToken(ctx, cmd, ref, in.ConfigDigest, 0)
}

func (s *Service) RotateRunToken(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, in agentbiz.RotateTokenInput) (agentbiz.Execution, error) {
	if in.ExpectedTokenEpoch < 1 {
		return agentbiz.Execution{}, errs.Invalid("invalid_token_epoch", "令牌代次必须为正整数")
	}
	return s.issueRunToken(ctx, cmd, ref, "", in.ExpectedTokenEpoch)
}

// The attempt lock serializes issuances. Keep a separate receipt per key so
// an earlier retry cannot replace a newer secret, even after many rotations.
func (a *attemptLock) recordIssue(ctx context.Context, tx *sql.Tx, cmd agentbiz.RuntimeCommand, configDigest string, expected int64) error {
	tenant := cmd.Subject.TenantID()
	principal := "runtime:" + cmd.Subject.RuntimeID() + ":" + strconv.FormatInt(cmd.KeyEpoch, 10)
	scope := sourceKey(cmd.InstanceID, a.ref.ProjectID, a.ref.RunID, strconv.Itoa(a.ref.Attempt))
	key := sourceKey(cmd.IdempotencyKey)
	operation, input := "agent_attempt.start", configDigest
	if expected != 0 {
		operation, input = "agent_attempt.rotate", strconv.FormatInt(expected, 10)
	}
	hash := sha256.Sum256([]byte(input))
	var previous []byte
	var epoch int64
	err := tx.QueryRowContext(ctx, `SELECT request_hash,(outcome->>'tokenEpoch')::bigint FROM agent_receipts
		WHERE (tenant_id,principal,scope,operation,request_key)=($1,$2,$3,$4,$5)`,
		tenant, principal, scope, operation, key).Scan(&previous, &epoch)
	if err == nil {
		if !bytes.Equal(previous, hash[:]) {
			return errs.Conflict("idempotency_conflict", "幂等键已用于其他请求")
		}
		status := a.status()
		status.TokenEpoch = epoch
		return errs.Conflict("secret_already_issued", "凭据仅签发时显示一次，遗失后请轮换").WithDetails(status)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if expected == 0 {
		if configDigest != a.Config.Digest {
			return errs.Conflict("config_mismatch", "配置摘要与领取时不一致")
		}
		if a.Run.Status != "claimed" || a.tokenEpoch != 0 {
			return errs.Conflict("invalid_state", "仅可启动已领取的执行代次")
		}
	} else if a.Run.Status != "running" {
		return errs.Conflict("invalid_state", "仅运行中可轮换令牌")
	} else if a.tokenEpoch != expected {
		return errs.Conflict("token_epoch_conflict", "令牌代次已变化，请重新查询")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_receipts
		(tenant_id,principal,scope,operation,request_key,request_hash,outcome)
		VALUES ($1,$2,$3,$4,$5,$6,jsonb_build_object('tokenEpoch',$7::bigint))`,
		tenant, principal, scope, operation, key, hash[:], a.tokenEpoch+1)
	return err
}

func (s *Service) issueRunToken(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, configDigest string, expected int64) (agentbiz.Execution, error) {
	var out agentbiz.Execution
	status, err := s.controlAttempt(ctx, cmd, ref, func(tx *sql.Tx, a *attemptLock) error {
		if err := a.recordIssue(ctx, tx, cmd, configDigest, expected); err != nil {
			return err
		}
		tenantID := cmd.Subject.TenantID()
		if expected == 0 {
			r, err := s.transitionTx(ctx, tx, tenantID, a.Run, "running", "")
			if err != nil {
				return err
			}
			a.Run = r
		}
		token, digest := newRunToken(ref)
		var expires time.Time
		err := tx.QueryRowContext(ctx, `UPDATE agent_attempts SET
			started_at=COALESCE(started_at,clock_timestamp()), token_epoch=token_epoch+1,
			token_digest=$5,token_expires_at=LEAST(clock_timestamp()+interval '120 seconds',$6)
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4
			RETURNING token_epoch,token_expires_at`,
			tenantID, ref.ProjectID, ref.RunID, ref.Attempt, digest[:], a.Deadline).Scan(&a.tokenEpoch, &expires)
		if err != nil {
			return err
		}
		r, c := a.Run, a.Config
		out = agentbiz.Execution{
			Token: token, TokenExpiresAt: expires.UTC(),
			RecordID: r.RecordID, AgentID: r.AgentID, TriggeredBy: r.TriggeredBy, Mode: r.Mode,
			Instruction: r.Instruction, SourceCommentID: r.SourceCommentID, CommentRevision: r.CommentRevision,
			Resume: a.resume, Config: agentbiz.ConfigContent{RuntimeID: c.RuntimeID, Profile: c.Profile, Model: c.Model,
				Instructions: c.Instructions, Skills: c.Skills, MCP: c.MCP},
		}
		return nil
	})
	if err != nil {
		return agentbiz.Execution{}, err
	}
	out.AttemptStatus = status
	return out, nil
}
