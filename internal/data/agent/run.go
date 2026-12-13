package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type runTarget struct {
	tenant, project, record string
}

func runNotFound() error {
	return errs.Concealed("agent_run_not_found", "执行记录不存在或无法访问")
}

func appendState(ctx context.Context, tx *sql.Tx, tenantID string, run agentbiz.Run) error {
	payload, err := json.Marshal(struct {
		Status string `json:"status"`
		Reason string `json:"reason,omitempty"`
	}{run.Status, run.Reason})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_run_activities
		(tenant_id,project_id,run_id,seq,attempt,kind,origin,payload)
		VALUES ($1,$2,$3,$4,$5,'state','server',$6)`,
		tenantID, run.ProjectID, run.ID, run.LastSeq, run.Attempt, payload)
	return err
}

// transitionTx is internal. The caller checks authority and any lease in the
// same transaction. The guarded UPDATE locks and compares the observed state;
// reserving the activity sequence here makes a rollback gap-free.
func (s *Service) transitionTx(ctx context.Context, tx *sql.Tx, tenantID string, run agentbiz.Run, to, reason string) (agentbiz.Run, error) {
	invalid := errs.Conflict("invalid_state", "执行状态已变化或不允许该操作")
	if !run.CanTransition(to, reason) {
		return agentbiz.Run{}, invalid
	}
	err := tx.QueryRowContext(ctx, `UPDATE agent_runs SET status=$7, reason=NULLIF($8,''),
		revision=revision+1,last_seq=last_seq+1,attempt=attempt+CASE WHEN $7='claimed' THEN 1 ELSE 0 END,
		ended_at=CASE WHEN $9 THEN clock_timestamp() END
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND status=$4 AND revision=$5 AND attempt=$6
		RETURNING revision,last_seq,attempt,ended_at`, tenantID, run.ProjectID, run.ID, run.Status, run.Revision, run.Attempt, to, reason, agentbiz.RunEnded(to)).
		Scan(&run.Revision, &run.LastSeq, &run.Attempt, &run.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return agentbiz.Run{}, invalid
	}
	if err != nil {
		return agentbiz.Run{}, err
	}
	if (run.Status == "claimed" || run.Status == "running") && to != "running" {
		if err = s.retireAttempt(ctx, tx, tenantID, run, reason); err != nil {
			return agentbiz.Run{}, err
		}
	}
	run.Status, run.Reason = to, reason
	if err = appendState(ctx, tx, tenantID, run); err != nil {
		return agentbiz.Run{}, err
	}
	if to == "failed" || to == "completed" {
		if err = s.notifyRunTx(ctx, tx, tenantID, run); err != nil {
			return agentbiz.Run{}, err
		}
	}
	return run, nil
}
