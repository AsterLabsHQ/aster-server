package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
)

type AskInput struct {
	Question string `json:"question"`
}

type ActionInput struct {
	ExpectedRevision int64  `json:"expectedRevision"`
	QuestionSeq      int64  `json:"questionSeq,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	Answer           string `json:"answer,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type ActivityInput struct {
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

type ActivitiesInput struct {
	Items []ActivityInput `json:"items"`
}

type UsageInput struct {
	SampleNo     int64  `json:"sampleNo"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CostMicros   *int64 `json:"costMicros,omitempty"`
	Currency     string `json:"currency,omitempty"`
}

type FinishInput struct {
	Status  string      `json:"status"`
	Reason  string      `json:"reason,omitempty"`
	Summary string      `json:"summary,omitempty"`
	Usage   *UsageInput `json:"usage,omitempty"`
}

type StoppedInput struct{}

type ActionResult struct {
	EventID     string `json:"eventId,omitempty"`
	CommentID   string `json:"commentId,omitempty"`
	Status      string `json:"status,omitempty"`
	Revision    int64  `json:"revision,omitempty"`
	FirstSeq    int64  `json:"firstSeq,omitempty"`
	LastSeq     int64  `json:"lastSeq,omitempty"`
	QuestionSeq int64  `json:"questionSeq,omitempty"`
	AnswerSeq   int64  `json:"answerSeq,omitempty"`
	ResultSeq   int64  `json:"resultSeq,omitempty"`
	SampleNo    int64  `json:"sampleNo,omitempty"`
	Stop        bool   `json:"stop,omitempty"`
}

type ResumeInfo struct {
	QuestionSeq int64  `json:"questionSeq"`
	AnswerSeq   int64  `json:"answerSeq"`
	Question    string `json:"question,omitempty"`
	Answer      string `json:"answer,omitempty"`
}

// The caller has locked the Run and rechecked the principal. Receipts contain
// only coordinates and status, never messages, credentials or model output.
func actionReceipt(ctx context.Context, tx *sql.Tx, tenant, principal, scope, op, key string, input any, apply func() (ActionResult, error)) (ActionResult, error) {
	var out ActionResult
	if !validate.ConfigIdentifier(key) {
		return out, errs.Invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	data, err := json.Marshal(input)
	if err != nil {
		return out, err
	}
	hash := sha256.Sum256(data)
	var old, outcome []byte
	key = sourceKey(key)
	err = tx.QueryRowContext(ctx, `SELECT request_hash,outcome FROM agent_receipts
		WHERE (tenant_id,principal,scope,operation,request_key)=($1,$2,$3,$4,$5)`, tenant, principal, scope, op, key).Scan(&old, &outcome)
	if err == nil {
		if !bytes.Equal(old, hash[:]) {
			return out, errs.Conflict("idempotency_conflict", "该幂等键已用于不同的请求")
		}
		err = json.Unmarshal(outcome, &out)
		return out, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	out, err = apply()
	if err != nil {
		return ActionResult{}, err
	}
	outcome, err = json.Marshal(out)
	if err != nil {
		return ActionResult{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_receipts
		(tenant_id,principal,scope,operation,request_key,request_hash,outcome) VALUES($1,$2,$3,$4,$5,$6,$7)`, tenant, principal, scope, op, key, hash[:], outcome)
	return out, err
}

func appendActivityTx(ctx context.Context, tx *sql.Tx, tenant string, r *Run, kind, origin string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `UPDATE agent_runs SET last_seq=last_seq+1
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND attempt=$4 RETURNING last_seq`,
		tenant, r.ProjectID, r.ID, r.Attempt).Scan(&r.LastSeq)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_run_activities(tenant_id,project_id,run_id,seq,attempt,kind,origin,payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, tenant, r.ProjectID, r.ID, r.LastSeq, r.Attempt, kind, origin, data)
	return err
}
