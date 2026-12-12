package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
)

// The unique source includes tenant, project, kind and agent in separate
// columns. Hash only the remaining coordinates. No raw client keys are stored.
func sourceKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func validInstruction(text string) bool {
	return len(text) <= 8192 && utf8.ValidString(text) && strings.TrimSpace(text) != "" &&
		!configCredential.MatchString(text) && !strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	})
}

func (s *Service) StartRun(ctx context.Context, cmd Command, projectID, recordID string, input StartRunInput) (Run, error) {
	if cmd.Subject.Kind() != authz.Member {
		return Run{}, triggerDenied()
	}
	if !validate.ConfigIdentifier(projectID) || !platformid.IsValidUUIDv7(recordID) {
		return Run{}, runNotFound()
	}
	if !validate.ConfigIdentifier(cmd.IdempotencyKey) {
		return Run{}, errs.Invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	if input.Mode == "" {
		input.Mode = "consult"
	}
	if !validate.ConfigIdentifier(input.AgentID) || (input.Mode != "consult" && input.Mode != "execute") ||
		!validInstruction(input.Instruction) {
		return Run{}, errs.Invalid("invalid_run_input", "请提供有效的智能体、模式和本次指令")
	}
	body, err := json.Marshal(input)
	if err != nil {
		return Run{}, err
	}
	hash := sha256.Sum256(body)
	user := cmd.Subject
	t := runTarget{user.TenantID(), projectID, recordID}
	key := sourceKey(user.MemberID(), recordID, cmd.IdempotencyKey)
	r := Run{ProjectID: projectID, RecordID: recordID, AgentID: input.AgentID, TriggeredBy: user.MemberID(),
		Mode: input.Mode, Instruction: input.Instruction, TriggerKind: "manual", Status: "queued"}
	var result Run
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := t.lockMembers(ctx, tx, []string{r.TriggeredBy, r.AgentID}); err != nil {
			return err
		}
		if err := t.authorizeInitiator(ctx, tx, user, true); err != nil {
			if errs.HasCode(err, "agent_token_read_only") {
				return triggerDenied()
			}
			return err
		}
		pin, err := t.pin(ctx, tx, r.AgentID)
		if errors.Is(err, sql.ErrNoRows) {
			return triggerDenied()
		}
		if err != nil {
			return err
		}
		if err = t.authorizeAgent(ctx, tx, r, pin); err != nil {
			if rejected(err) {
				return triggerDenied()
			}
			return err
		}
		result, err = t.insertRun(ctx, tx, r, pin, key, hash[:])
		return err
	})
	if err != nil {
		return Run{}, err
	}
	return result, nil
}

// The unique key serializes concurrent submissions. On conflict use a fresh
// READ COMMITTED statement to see the winning transaction, including its state
// activity. A redelivery never resets the state or appends a second activity.
func (t runTarget) insertRun(ctx context.Context, tx *sql.Tx, r Run, pin runPin, key string, requestHash []byte) (Run, error) {
	id, err := platformid.NewString()
	if err != nil {
		return Run{}, err
	}
	r.ID, r.ConfigVersion, r.Revision, r.LastSeq = id, pin.version, 1, 1
	err = tx.QueryRowContext(ctx, `INSERT INTO agent_runs
		(tenant_id,project_id,id,record_id,agent_id,triggered_by,config_version,runtime_id,config_digest,
		 trigger_kind,source_key,source_event_id,comment_id,comment_revision,request_hash,instruction,
		 mode,status,reason,max_seconds,last_seq,ended_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),NULLIF($13,'')::uuid,
		 NULLIF($14::bigint,0),$15,NULLIF($16,''),$17,$18,NULLIF($19,''),$20,1,
		 CASE WHEN $18='failed' THEN clock_timestamp() END)
		ON CONFLICT (tenant_id,project_id,agent_id,trigger_kind,source_key) DO NOTHING
		RETURNING created_at,ended_at`, t.tenant, t.project, r.ID, t.record, r.AgentID, r.TriggeredBy,
		pin.version, pin.runtimeID, pin.digest, r.TriggerKind, key, r.SourceEventID, r.SourceCommentID,
		r.CommentRevision, requestHash, r.Instruction, r.Mode, r.Status, r.Reason, pin.maxSeconds).
		Scan(&r.CreatedAt, &r.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		if r.TriggerKind != "manual" {
			return Run{}, nil
		}
		var previous []byte
		err = tx.QueryRowContext(ctx, `SELECT id,request_hash FROM agent_runs
			WHERE tenant_id=$1 AND project_id=$2 AND agent_id=$3 AND trigger_kind='manual'
			AND source_key=$4 AND record_id=$5 AND triggered_by=$6`,
			t.tenant, t.project, r.AgentID, key, t.record, r.TriggeredBy).Scan(&id, &previous)
		if err != nil {
			return Run{}, err
		}
		if !bytes.Equal(previous, requestHash) {
			return Run{}, errs.Conflict("idempotency_conflict", "该幂等键已用于不同的请求")
		}
		return scanRun(tx.QueryRowContext(ctx, runSelect+` AND id=$4`, t.tenant, t.project, r.TriggeredBy, id))
	}
	if err != nil {
		return Run{}, err
	}
	if err = appendState(ctx, tx, t.tenant, r); err != nil {
		return Run{}, err
	}
	return r, nil
}
