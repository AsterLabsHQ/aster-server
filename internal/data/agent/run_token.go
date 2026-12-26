package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
)

const runTokenPrefix = "aru1_"

func newRunToken(ref agentbiz.AttemptRef) (string, [sha256.Size]byte) {
	var secret [32]byte
	rand.Read(secret[:])
	token := runTokenPrefix + ref.RunID + "." + strconv.Itoa(ref.Attempt) + "." + base64.RawURLEncoding.EncodeToString(secret[:])
	return token, sha256.Sum256([]byte(token))
}

func parseRunToken(token string) (agentbiz.AttemptRef, bool) {
	// Reject alternate encodings, overflowing attempt numbers, and arbitrary
	// input sizes before allocating a buffer or accessing the database.
	encodedLen := base64.RawURLEncoding.EncodedLen(32)
	fixed := len(runTokenPrefix) + 36 + 2 + encodedLen
	if len(token) < fixed+1 || len(token) > fixed+10 {
		return agentbiz.AttemptRef{}, false
	}
	raw, ok := strings.CutPrefix(token, runTokenPrefix)
	runID, rest, _ := strings.Cut(raw, ".")
	n, encoded, _ := strings.Cut(rest, ".")
	if !ok || !platformid.IsValidUUIDv7(runID) || len(encoded) != encodedLen {
		return agentbiz.AttemptRef{}, false
	}
	attempt, err := strconv.ParseInt(n, 10, 32)
	if err != nil || attempt < 1 || n != strconv.FormatInt(attempt, 10) {
		return agentbiz.AttemptRef{}, false
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(secret) != 32 {
		return agentbiz.AttemptRef{}, false
	}
	return agentbiz.AttemptRef{RunID: runID, Attempt: int(attempt)}, true
}

// ResolveRunToken authenticates a delegated subject. A subsequent business
// operation still needs to recheck authority and fence its own transaction.
func (s *Service) ResolveRunToken(ctx context.Context, tenantID, token string) (agentbiz.RunScope, error) {
	return s.withRunToken(ctx, tenantID, token, nil, nil)
}

// WithRun implements the gate for the commands of other contexts.
func (s *Service) WithRun(ctx context.Context, command agenttx.RunCommand) error {
	denied := errs.Forbidden("agent_tool_forbidden", "本次执行不能使用此工具")
	var permission string
	switch command.Tool {
	case agentbiz.ToolAddComment:
		permission = "agent_run.comment_add"
	case agentbiz.ToolPatchRecord:
		permission = "agent_run.record_patch"
	default:
		return denied
	}
	tenant := command.Subject.TenantID()
	_, err := s.withRunToken(ctx, tenant, command.Token, command.Lock, func(tx *sql.Tx, scope agentbiz.RunScope, a *attemptLock) error {
		if command.Subject != scope.Subject || !scope.Allows(command.Tool) {
			return denied
		}
		if _, err := authz.NewProjectContext(tx, command.Subject, tenant, scope.Subject.ProjectID(), permission); err != nil {
			return err
		}
		evidence, err := command.Apply(tx, scope)
		if err != nil {
			return err
		}
		if evidence != nil {
			if err := appendActivityTx(ctx, tx, tenant, &a.Run, "tool", "server", evidence); err != nil {
				return err
			}
		}
		return a.stillHeld(ctx, tx, "执行期间凭据已失效，改动没有保存")
	})
	return err
}

// stillHeld reads the clock again after the writes of a command.
func (a *attemptLock) stillHeld(ctx context.Context, tx *sql.Tx, message string) error {
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&a.now); err != nil {
		return err
	}
	if !a.now.Before(*a.tokenExpires) || a.lossReason(false) != "" {
		return errs.Conflict("lease_lost", message)
	}
	return nil
}

// Every R command repeats the digest, token epoch, authorization and lease
// checks in its write transaction. An HTTP subject alone is never authority.
// lock runs first, because the locks of a work item come before those of a run.
func (s *Service) withRunToken(ctx context.Context, tenantID, token string, lock func(*sql.Tx, agentbiz.RunScope) error,
	apply func(*sql.Tx, agentbiz.RunScope, *attemptLock) error,
) (agentbiz.RunScope, error) {
	invalid := errs.Unauthorized(errs.CodeUnauthenticated, "执行凭据无效或已过期")
	ref, ok := parseRunToken(token)
	if !ok || !validate.ConfigIdentifier(tenantID) {
		return agentbiz.RunScope{}, invalid
	}
	digest := sha256.Sum256([]byte(token))
	var result agentbiz.RunScope
	var revoked bool
	var authenticated bool
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Only discover coordinates here. Locking this row first would invert
		// the lock order used by D rotation and attempt recovery.
		var cmd agentbiz.RuntimeCommand
		var runtimeID string
		var agentID, humanID string
		var epoch int64
		err := tx.QueryRowContext(ctx, `SELECT a.project_id,a.runtime_id,a.instance_id,a.key_epoch,a.token_epoch,
				r.record_id,r.agent_id,r.triggered_by,r.mode
			FROM agent_attempts a JOIN agent_runs r ON (r.tenant_id,r.project_id,r.id)=(a.tenant_id,a.project_id,a.run_id)
			WHERE a.tenant_id=$1 AND a.run_id=$2 AND a.attempt=$3 AND a.token_digest=$4
			AND a.released_at IS NULL AND a.token_expires_at>clock_timestamp()`,
			tenantID, ref.RunID, ref.Attempt, digest[:]).Scan(&ref.ProjectID, &runtimeID, &cmd.InstanceID, &cmd.KeyEpoch, &epoch,
			&result.RecordID, &agentID, &humanID, &result.Mode)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid
		}
		if err != nil {
			return err
		}
		cmd.Subject, err = authz.NewRuntimeSubject(tenantID, runtimeID)
		if err != nil {
			return invalid
		}
		agent, err := authz.NewMemberSubject(tenantID, agentID)
		if err != nil {
			return invalid
		}
		human, err := authz.NewMemberSubject(tenantID, humanID)
		if err != nil {
			return invalid
		}
		result.Subject, err = authz.NewAgentDelegatedSubject(agent, human, ref.ProjectID, ref.RunID, ref.Attempt)
		if err != nil {
			return invalid
		}
		var denied error
		if lock != nil {
			// A lost access also denies these locks. Check the run first, so
			// that it ends, and report the denial only if the run is still valid.
			if denied = lock(tx, result); denied != nil && !publicDenial(denied) {
				authenticated = true
				return denied
			}
		}
		a, err := s.lockAttempt(ctx, tx, cmd, ref)
		if err != nil {
			return err
		}
		if a.released || a.Run.Status != "running" || !a.now.Before(a.lease.LeasedUntil) ||
			epoch < 1 || epoch != a.tokenEpoch || subtle.ConstantTimeCompare(a.tokenDigest, digest[:]) != 1 ||
			a.tokenExpires == nil || !a.now.Before(*a.tokenExpires) {
			return invalid
		}
		// Only the current, unexpired secret can trigger revocation.
		// Commit it before denying authentication so a later role grant
		// cannot resurrect an already rejected delegation.
		if a.loss == "access_revoked" {
			revoked = true
			return s.loseAttempt(ctx, tx, tenantID, a.Run, a.loss)
		}
		if a.loss != "" {
			return invalid
		}
		result.Tools = a.Config.MCP.Tools
		if denied == nil && apply == nil {
			return nil
		}
		authenticated = true
		if denied != nil {
			return denied
		}
		return apply(tx, result, a)
	})
	if err != nil {
		if authenticated {
			return agentbiz.RunScope{}, err
		}
		if publicDenial(err) || errors.Is(err, authz.ErrInvalidSubject) {
			return agentbiz.RunScope{}, invalid
		}
		return agentbiz.RunScope{}, err
	}
	if revoked {
		return agentbiz.RunScope{}, invalid
	}
	return result, nil
}

func publicDenial(err error) bool {
	e, ok := errs.As(err)
	return ok && e.Status < 500
}
