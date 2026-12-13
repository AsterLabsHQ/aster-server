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
func (s *Service) ResolveRunToken(ctx context.Context, tenantID, token string) (authz.Subject, error) {
	return s.withRunToken(ctx, tenantID, token, nil)
}

// Every R command repeats the digest, token epoch, authorization and lease
// checks in its write transaction. An HTTP subject alone is never authority.
func (s *Service) withRunToken(ctx context.Context, tenantID, token string, apply func(*sql.Tx, authz.Subject, *attemptLock) error) (authz.Subject, error) {
	invalid := errs.Unauthorized(errs.CodeUnauthenticated, "执行凭据无效或已过期")
	ref, ok := parseRunToken(token)
	if !ok || !validate.ConfigIdentifier(tenantID) {
		return authz.Subject{}, invalid
	}
	digest := sha256.Sum256([]byte(token))
	var result authz.Subject
	var revoked bool
	var authenticated bool
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Only discover coordinates here. Locking this row first would invert
		// the lock order used by D rotation and attempt recovery.
		var cmd agentbiz.RuntimeCommand
		var runtimeID string
		var epoch int64
		err := tx.QueryRowContext(ctx, `SELECT project_id,runtime_id,instance_id,key_epoch,token_epoch
			FROM agent_attempts WHERE tenant_id=$1 AND run_id=$2 AND attempt=$3 AND token_digest=$4
			AND released_at IS NULL AND token_expires_at>clock_timestamp()`,
			tenantID, ref.RunID, ref.Attempt, digest[:]).Scan(&ref.ProjectID, &runtimeID, &cmd.InstanceID, &cmd.KeyEpoch, &epoch)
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
		agent, err := authz.NewMemberSubject(tenantID, a.Run.AgentID)
		if err != nil {
			return invalid
		}
		human, err := authz.NewMemberSubject(tenantID, a.Run.TriggeredBy)
		if err != nil {
			return invalid
		}
		result, err = authz.NewAgentDelegatedSubject(agent, human, ref.ProjectID, ref.RunID, ref.Attempt)
		if err == nil && apply != nil {
			authenticated = true
			return apply(tx, result, a)
		}
		return err
	})
	if err != nil {
		if authenticated {
			return authz.Subject{}, err
		}
		if e, ok := errs.As(err); ok && e.Status < 500 || errors.Is(err, authz.ErrInvalidSubject) {
			return authz.Subject{}, invalid
		}
		return authz.Subject{}, err
	}
	if revoked {
		return authz.Subject{}, invalid
	}
	return result, nil
}
