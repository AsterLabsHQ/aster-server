package agent

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

// The lock order for D reports is identical to Start and Renew. A delayed
// request can re-read its own small receipt but never mutate a successor.
func (s *Service) report(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, op string, input any, apply func(*sql.Tx, *attemptLock) (agentbiz.ActionResult, error)) (agentbiz.ActionResult, error) {
	if err := validateAttemptRef(ref); err != nil {
		return agentbiz.ActionResult{}, err
	}
	tenant := cmd.Subject.TenantID()
	principal := "runtime:" + cmd.Subject.RuntimeID() + ":" + strconv.FormatInt(cmd.KeyEpoch, 10)
	scope := sourceKey(cmd.InstanceID, ref.ProjectID, ref.RunID, strconv.Itoa(ref.Attempt))
	var out agentbiz.ActionResult
	var denial error
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := validateRuntimeCommand(tx, cmd, "agent_runtime.report"); err != nil {
			return err
		}
		a, err := s.lockAttempt(ctx, tx, cmd, ref)
		if err != nil {
			return err
		}
		if a.loss == "" {
			// If the deadline expires while writing, roll back the entire batch,
			// including its receipt, before recording the loss.
			err = platformdb.WithSavepoint(ctx, tx, func() error {
				out, err = actionReceipt(ctx, tx, tenant, principal, scope, op, cmd.IdempotencyKey, input, func() (agentbiz.ActionResult, error) {
					if a.released {
						if op == "agent_attempt.finish" {
							return agentbiz.ActionResult{}, errs.Conflict("outcome_conflict", "本代已释放，无法重复结算")
						}
						return agentbiz.ActionResult{}, errs.Conflict("lease_lost", "本代已释放，请停止执行")
					}
					if a.Run.Status != "running" && op != "agent_attempt.finish" {
						return agentbiz.ActionResult{}, errs.Conflict("invalid_state", "仅运行中的代次可上报")
					}
					return apply(tx, a)
				})
				if a.released {
					out.Stop = true
					return err
				}
				if err == nil && op != "agent_attempt.finish" {
					err = s.leases.Fence(ctx, tx, &a.lease)
				}
				lost := errors.Is(err, jobs.ErrLeaseLost)
				if err != nil && !lost {
					return err
				}
				if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&a.now); err != nil {
					return err
				}
				a.loss = a.lossReason(lost)
				if a.loss != "" {
					return platformdb.ErrRollbackSavepoint
				}
				return nil
			})
			if err != nil || a.loss == "" {
				return err
			}
		}
		denial = errs.Conflict("lease_lost", "执行代次已失去租约，请停止执行")
		if a.loss == "access_revoked" {
			denial = errs.Forbidden("access_revoked", "执行权限已失效，请停止执行")
		}
		return s.loseAttempt(ctx, tx, tenant, a.Run, a.loss)
	})
	if err != nil {
		return agentbiz.ActionResult{}, err
	}
	if denial != nil {
		return agentbiz.ActionResult{}, denial
	}
	return out, nil
}

func (s *Service) ReportActivities(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, in agentbiz.ActivitiesInput) (agentbiz.ActionResult, error) {
	if len(in.Items) > 50 {
		return agentbiz.ActionResult{}, errs.PayloadTooLarge("batch_too_large", "每次最多上报 50 条活动")
	}
	invalid := errs.Unprocessable("invalid_activity", "请提供有效的活动类型、不超过 8 KiB 的摘要和完整的计划步骤")
	if len(in.Items) == 0 {
		return agentbiz.ActionResult{}, invalid
	}
	for _, item := range in.Items {
		switch item.Kind {
		case "plan", "tool", "progress", "error":
		default:
			return agentbiz.ActionResult{}, invalid
		}
		if item.Steps != nil && (item.Kind != "plan" || !agentbiz.ValidPlanSteps(item.Steps)) {
			return agentbiz.ActionResult{}, invalid
		}
		if (item.Steps == nil || item.Summary != "") && (len(item.Summary) > 8192 || !agentbiz.SafeConfigText(item.Summary)) {
			return agentbiz.ActionResult{}, invalid
		}
	}
	return s.report(ctx, cmd, ref, "agent_attempt.activities", in, func(tx *sql.Tx, a *attemptLock) (agentbiz.ActionResult, error) {
		r, planSeq := a.Run, int64(0)
		for _, item := range in.Items {
			payload := make(map[string]any, 2)
			if item.Summary != "" {
				payload["summary"] = item.Summary
			}
			if item.Steps != nil {
				payload["steps"] = item.Steps
			}
			if err := appendActivityTx(ctx, tx, cmd.Subject.TenantID(), &r, item.Kind, "daemon", payload); err != nil {
				return agentbiz.ActionResult{}, err
			}
			if item.Steps != nil {
				planSeq = r.LastSeq
			}
		}
		if planSeq != 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_runs SET plan_seq=$4 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
				cmd.Subject.TenantID(), r.ProjectID, r.ID, planSeq); err != nil {
				return agentbiz.ActionResult{}, err
			}
		}
		return agentbiz.ActionResult{FirstSeq: a.Run.LastSeq + 1, LastSeq: r.LastSeq}, nil
	})
}

func (s *Service) ReportUsage(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, in agentbiz.UsageInput) (agentbiz.ActionResult, error) {
	return s.report(ctx, cmd, ref, "agent_attempt.usage", in, func(tx *sql.Tx, a *attemptLock) (agentbiz.ActionResult, error) {
		return agentbiz.ActionResult{SampleNo: in.SampleNo}, appendUsage(ctx, tx, cmd.Subject.TenantID(), ref, in)
	})
}

var usageCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

// The attempt is locked. Accept exact retransmissions even out of order.
// Unknown costs stay unknown and may only become known once per attempt.
func appendUsage(ctx context.Context, tx *sql.Tx, tenant string, ref agentbiz.AttemptRef, in agentbiz.UsageInput) error {
	if in.SampleNo < 1 || in.InputTokens < 0 || in.OutputTokens < 0 ||
		(in.CostMicros == nil && in.Currency != "") ||
		(in.CostMicros != nil && (*in.CostMicros < 0 || !usageCurrency.MatchString(in.Currency))) {
		return errs.Unprocessable("invalid_usage", "采样序号、用量或费用无效")
	}
	var prev agentbiz.UsageInput
	// Probe the primary key for an exact duplicate and the latest sample.
	// Sorting the complete history on every heartbeat would be quadratic.
	err := tx.QueryRowContext(ctx, `WITH samples AS NOT MATERIALIZED (
			SELECT sample_no,input_tokens,output_tokens,cost_micros,COALESCE(currency,'') AS currency
			FROM agent_usage WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4
		) SELECT * FROM (
			SELECT * FROM samples WHERE sample_no=$5
			UNION ALL (SELECT * FROM samples ORDER BY sample_no DESC LIMIT 1)
		) candidates ORDER BY (sample_no=$5) DESC LIMIT 1`, tenant, ref.ProjectID, ref.RunID, ref.Attempt, in.SampleNo).
		Scan(&prev.SampleNo, &prev.InputTokens, &prev.OutputTokens, &prev.CostMicros, &prev.Currency)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if in.SampleNo == prev.SampleNo {
		if in.InputTokens == prev.InputTokens && in.OutputTokens == prev.OutputTokens && in.Currency == prev.Currency &&
			(in.CostMicros == nil || *in.CostMicros == *prev.CostMicros) {
			return nil
		}
		return errs.Conflict("sample_conflict", "该采样序号已用于不同的用量")
	}
	if in.SampleNo < prev.SampleNo || in.InputTokens < prev.InputTokens || in.OutputTokens < prev.OutputTokens ||
		(prev.CostMicros != nil && (in.CostMicros == nil || prev.Currency != in.Currency || *in.CostMicros < *prev.CostMicros)) {
		return errs.Unprocessable("usage_regressed", "累计值不得减少，币种不得改变")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_usage
		(tenant_id,project_id,run_id,attempt,sample_no,input_tokens,output_tokens,cost_micros,currency)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''))`, tenant, ref.ProjectID, ref.RunID, ref.Attempt,
		in.SampleNo, in.InputTokens, in.OutputTokens, in.CostMicros, in.Currency)
	return err
}

func (s *Service) Finish(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, in agentbiz.FinishInput) (agentbiz.ActionResult, error) {
	if (in.Summary != "" && (len(in.Summary) > 8192 || !agentbiz.SafeConfigText(in.Summary))) ||
		(in.Reason != "" && (len(in.Reason) > 512 || !agentbiz.SafeConfigText(in.Reason))) {
		return agentbiz.ActionResult{}, errs.Unprocessable("invalid_result", "请提供有效的执行摘要和退出原因")
	}
	tenant := cmd.Subject.TenantID()
	return s.report(ctx, cmd, ref, "agent_attempt.finish", in, func(tx *sql.Tx, a *attemptLock) (agentbiz.ActionResult, error) {
		r := a.Run
		if (r.Status == "claimed" && (in.Usage != nil || (in.Status != "prepare_failed" && in.Status != "abandoned"))) ||
			(r.Status == "running" && in.Status != "completed" && in.Status != "failed") {
			return agentbiz.ActionResult{}, errs.Unprocessable("invalid_result", "结果与当前执行阶段不匹配")
		}
		if in.Usage != nil {
			if err := appendUsage(ctx, tx, tenant, ref, *in.Usage); err != nil {
				return agentbiz.ActionResult{}, err
			}
		}
		payload := map[string]string{"summary": in.Summary, "reason": in.Reason, "status": in.Status}
		if err := appendActivityTx(ctx, tx, tenant, &r, "result", "daemon", payload); err != nil {
			return agentbiz.ActionResult{}, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE agent_attempts SET result_code=$5,result_seq=$6,stopped_at=clock_timestamp()
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4`,
			tenant, r.ProjectID, r.ID, r.Attempt, in.Status, r.LastSeq)
		if err != nil {
			return agentbiz.ActionResult{}, err
		}
		if err = s.leases.Complete(ctx, tx, &a.lease); err != nil {
			return agentbiz.ActionResult{}, err
		}
		out := agentbiz.ActionResult{Stop: true, ResultSeq: r.LastSeq}
		if in.Status == "abandoned" {
			if err = s.loseAttempt(ctx, tx, tenant, r, "abandoned"); err != nil {
				return agentbiz.ActionResult{}, err
			}
			err = tx.QueryRowContext(ctx, `SELECT status,revision FROM agent_runs
				WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, r.ProjectID, r.ID).Scan(&out.Status, &out.Revision)
			return out, err
		}
		status, reason := in.Status, ""
		switch status {
		case "prepare_failed":
			status, reason = "failed", "prepare_failed"
		case "failed":
			reason = "execution_failed"
		}
		final, err := s.transitionTx(ctx, tx, tenant, r, status, reason)
		out.Status, out.Revision = final.Status, final.Revision
		return out, err
	})
}

// A stop acknowledgement proves only that a released process exited.
// It must remain possible after the user's execution permission disappeared.
func (s *Service) Stopped(ctx context.Context, cmd agentbiz.RuntimeCommand, ref agentbiz.AttemptRef, _ agentbiz.StoppedInput) (agentbiz.ActionResult, error) {
	if err := validateAttemptRef(ref); err != nil {
		return agentbiz.ActionResult{}, err
	}
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := validateRuntimeCommand(tx, cmd, "agent_runtime.stop"); err != nil {
			return err
		}
		a, err := s.lockAttempt(ctx, tx, cmd, ref)
		if err != nil {
			return err
		}
		if !a.released {
			// A machine heartbeat may signal loss before the cleanup worker.
			// Release only after validating the loss under the attempt lock.
			if a.loss == "" {
				return errs.Conflict("still_running", "请等待本代释放后再确认停止")
			}
			if err := s.loseAttempt(ctx, tx, cmd.Subject.TenantID(), a.Run, a.loss); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_attempts SET stopped_at=clock_timestamp()
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4
			AND released_at IS NOT NULL AND stopped_at IS NULL`, cmd.Subject.TenantID(), ref.ProjectID, ref.RunID, ref.Attempt)
		return err
	})
	if err != nil {
		return agentbiz.ActionResult{}, err
	}
	return agentbiz.ActionResult{Stop: true}, nil
}
