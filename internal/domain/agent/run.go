package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/platform/errs"
)

type StartRunInput struct {
	AgentID     string `json:"agentId"`
	Mode        string `json:"mode"`
	Instruction string `json:"instruction"`
}

type Run struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	RecordID        string     `json:"recordId"`
	AgentID         string     `json:"agentId"`
	TriggeredBy     string     `json:"triggeredBy"`
	TriggerKind     string     `json:"triggerKind"`
	SourceEventID   string     `json:"sourceEventId,omitempty"`
	SourceCommentID string     `json:"sourceCommentId,omitempty"`
	CommentRevision int64      `json:"commentRevision,omitempty"`
	ConfigVersion   int64      `json:"configVersion"`
	Mode            string     `json:"mode"`
	Instruction     string     `json:"instruction,omitempty"`
	Status          string     `json:"status"`
	Reason          string     `json:"reason,omitempty"`
	Revision        int64      `json:"revision"`
	LastSeq         int64      `json:"lastSeq"`
	Attempt         int        `json:"attempt"`
	CreatedAt       time.Time  `json:"createdAt"`
	EndedAt         *time.Time `json:"endedAt,omitempty"`
}

type Activity struct {
	Summary     string    `json:"summary,omitempty"`
	Question    string    `json:"question,omitempty"`
	Answer      string    `json:"answer,omitempty"`
	QuestionSeq int64     `json:"questionSeq,omitempty"`
	Seq         int64     `json:"seq"`
	Attempt     int       `json:"attempt"`
	Kind        string    `json:"kind"`
	Origin      string    `json:"origin"`
	Status      string    `json:"status,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

type RunFilter struct {
	RecordID, AgentID, SourceCommentID, TriggeredBy, Status, Cursor string
	Limit                                                           int
}

type RunPage struct {
	Items      []Run  `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

type ActivityPage struct {
	Items      []Activity `json:"items"`
	NextCursor int64      `json:"nextCursor,omitempty"`
}

type runTarget struct {
	tenant, project, record string
}

func runNotFound() error {
	return errs.Concealed("agent_run_not_found", "执行记录不存在或无法访问")
}

func ended(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}

func active(status string) bool {
	switch status {
	case "queued", "claimed", "running", "waiting_input", "suspended":
		return true
	}
	return false
}

// Source withdrawal and timeouts may stop any live run. Entering a new
// attempt is distinct from starting the process for that attempt.
func canTransition(from, to string) bool {
	if !active(from) {
		return false
	}
	switch to {
	case "failed", "cancelled":
		return true
	case "queued":
		return from == "claimed" || from == "waiting_input" || from == "suspended"
	case "claimed":
		return from == "queued"
	case "running":
		return from == "claimed"
	case "waiting_input":
		return from == "running" || from == "suspended"
	case "suspended":
		return from != "suspended"
	case "completed":
		return from == "running"
	}
	return false
}

func appendState(ctx context.Context, tx *sql.Tx, tenantID string, run Run) error {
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
func (s *Service) transitionTx(ctx context.Context, tx *sql.Tx, tenantID string, run Run, to, reason string) (Run, error) {
	invalid := errs.Conflict("invalid_state", "执行状态已变化或不允许该操作")
	if !canTransition(run.Status, to) || reason == "trigger_denied" {
		return Run{}, invalid
	}
	err := tx.QueryRowContext(ctx, `UPDATE agent_runs SET status=$7, reason=NULLIF($8,''),
		revision=revision+1,last_seq=last_seq+1,attempt=attempt+CASE WHEN $7='claimed' THEN 1 ELSE 0 END,
		ended_at=CASE WHEN $9 THEN clock_timestamp() END
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND status=$4 AND revision=$5 AND attempt=$6
		RETURNING revision,last_seq,attempt,ended_at`, tenantID, run.ProjectID, run.ID, run.Status, run.Revision, run.Attempt, to, reason, ended(to)).
		Scan(&run.Revision, &run.LastSeq, &run.Attempt, &run.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, invalid
	}
	if err != nil {
		return Run{}, err
	}
	if (run.Status == "claimed" || run.Status == "running") && to != "running" {
		if err = s.retireAttempt(ctx, tx, tenantID, run, reason); err != nil {
			return Run{}, err
		}
	}
	run.Status, run.Reason = to, reason
	if err = appendState(ctx, tx, tenantID, run); err != nil {
		return Run{}, err
	}
	if to == "failed" || to == "completed" {
		if err = s.notifyRunTx(ctx, tx, tenantID, run); err != nil {
			return Run{}, err
		}
	}
	return run, nil
}
