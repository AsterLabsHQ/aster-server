package agent

import (
	"bytes"
	"crypto/sha256"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRunTokenEncoding(t *testing.T) {
	ref := agentbiz.AttemptRef{RunID: runRecordID, Attempt: 7}
	token, digest := newRunToken(ref)
	got, ok := parseRunToken(token)
	if !ok || got != ref || digest != sha256.Sum256([]byte(token)) {
		t.Fatal("run token failed to round-trip")
	}
	bad := []string{"", token + "=", strings.ToUpper(token), strings.Replace(token, "aru1_", "art1_", 1)}
	for _, n := range []string{"0", "-1", "+1", "07", "2147483648", "7.1"} {
		bad = append(bad, strings.Replace(token, ".7.", "."+n+".", 1))
	}
	for i, value := range bad {
		if _, ok := parseRunToken(value); ok {
			t.Fatalf("accepted malformed run credential %d", i)
		}
	}
}

func requireInvalidRunToken(t *testing.T, svc *Service, tenant, token string) {
	t.Helper()
	scope, err := svc.ResolveRunToken(t.Context(), tenant, token)
	requireRuntimeError(t, err, 401, errs.CodeUnauthenticated)
	if scope.Subject != (authz.Subject{}) || scope.RecordID != "" || scope.Tools != nil {
		t.Fatal("invalid credential returned a subject")
	}
}

func requireDelegation(t *testing.T, svc *Service, token string, r agentbiz.Run, ref agentbiz.AttemptRef) {
	t.Helper()
	scope, err := svc.ResolveRunToken(t.Context(), "demo", token)
	subject := scope.Subject
	if err != nil || scope.RecordID != r.RecordID || scope.Mode != r.Mode || !subject.MatchesCredential(authz.CredentialAgentRun) ||
		subject.TenantID() != "demo" || subject.MemberID() != r.AgentID || subject.RepresentedMemberID() != r.TriggeredBy ||
		subject.ProjectID() != ref.ProjectID || subject.RunID() != ref.RunID || subject.Attempt() != ref.Attempt {
		t.Fatalf("wrong delegated subject: %+v, %v", subject, err)
	}
}

func TestAttemptStartAndRotateOnPostgres(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	ref := claim.AttemptRef
	_, err := s.Start(ctx, cmd, ref, agentbiz.StartInput{ConfigDigest: strings.Repeat("0", 64)})
	requireRuntimeError(t, err, 409, "config_mismatch")
	idle, err := s.Inspect(ctx, cmd, ref)
	if err != nil || idle.Stop || idle.Status != "claimed" || idle.TokenEpoch != 0 {
		t.Fatalf("bad digest changed attempt: %+v, %v", idle, err)
	}
	input := agentbiz.StartInput{ConfigDigest: claim.ConfigDigest}
	type result struct {
		exec agentbiz.Execution
		err  error
	}
	results := make(chan result, 2)
	for range cap(results) {
		go func() {
			x, err := s.Start(ctx, cmd, ref, input)
			results <- result{x, err}
		}()
	}
	first, replay := <-results, <-results
	if first.err != nil {
		first, replay = replay, first
	}
	x := first.exec
	if first.err != nil || x.Status != "running" || x.TokenEpoch != 1 || x.Token == "" || x.Stop ||
		x.RecordID != r.RecordID || x.Instruction != r.Instruction || x.Config.Instructions != testConfig().Instructions ||
		x.Config.RuntimeID != cmd.Subject.RuntimeID() || x.LeaseUntil == nil || !x.LeaseUntil.Equal(claim.LeaseUntil) ||
		x.TokenExpiresAt.After(claim.DeadlineAt) {
		t.Fatalf("unexpected start result, status %+v, err %v", x.AttemptStatus, first.err)
	}
	issued := requireRuntimeError(t, replay.err, 409, "secret_already_issued")
	if !reflect.DeepEqual(replay.exec, agentbiz.Execution{}) || !reflect.DeepEqual(issued.Details, x.AttemptStatus) {
		t.Fatal("start replay must expose only the non-secret status")
	}
	_, err = s.Start(ctx, cmd, ref, agentbiz.StartInput{ConfigDigest: strings.Repeat("0", 64)})
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	var digest []byte
	var started int
	if err := db.QueryRowContext(ctx, `SELECT token_digest,
		(SELECT count(*) FROM agent_run_activities WHERE payload->>'status'='running')
		FROM agent_attempts WHERE run_id=$1`, r.ID).Scan(&digest, &started); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(x.Token))
	if started != 1 || !bytes.Equal(digest, want[:]) {
		t.Fatal("expected a single state transition and only the SHA-256 digest")
	}
	requireDelegation(t, s, x.Token, r, ref)
	requireInvalidRunToken(t, s, "test-org", x.Token)
	forged, _ := newRunToken(ref)
	requireInvalidRunToken(t, s, "demo", forged)

	startCmd := cmd
	cmd.IdempotencyKey = uuid.NewString()
	rotate := agentbiz.RotateTokenInput{ExpectedTokenEpoch: 1}
	y, err := s.RotateRunToken(ctx, cmd, ref, rotate)
	if err != nil || y.Token == x.Token || y.TokenEpoch != 2 || y.LeaseUntil == nil || !y.LeaseUntil.Equal(*x.LeaseUntil) ||
		!reflect.DeepEqual(y.Config, x.Config) || y.Instruction != x.Instruction {
		t.Fatalf("rotation failed or extended lease: %+v, %v", y.AttemptStatus, err)
	}
	repeated, err := s.RotateRunToken(ctx, cmd, ref, rotate)
	requireRuntimeError(t, err, 409, "secret_already_issued")
	if !reflect.DeepEqual(repeated, agentbiz.Execution{}) {
		t.Fatal("rotation replay returned execution data")
	}
	firstRotation := cmd
	cmd.IdempotencyKey = uuid.NewString()
	_, err = s.RotateRunToken(ctx, cmd, ref, rotate)
	requireRuntimeError(t, err, 409, "token_epoch_conflict")
	requireInvalidRunToken(t, s, "demo", x.Token)
	requireDelegation(t, s, y.Token, r, ref)

	z, err := s.RotateRunToken(ctx, cmd, ref, agentbiz.RotateTokenInput{ExpectedTokenEpoch: 2})
	if err != nil || z.TokenEpoch != 3 {
		t.Fatalf("second rotation: %v", err)
	}
	// K1 → K2 → K1 must preserve the first result without replaying R
	// or allowing the original key to issue a fourth credential.
	repeated, err = s.RotateRunToken(ctx, firstRotation, ref, rotate)
	issued = requireRuntimeError(t, err, 409, "secret_already_issued")
	if !reflect.DeepEqual(repeated, agentbiz.Execution{}) || !reflect.DeepEqual(issued.Details, y.AttemptStatus) {
		t.Fatal("interleaved replay lost the original rotation receipt")
	}
	_, err = s.RotateRunToken(ctx, firstRotation, ref, agentbiz.RotateTokenInput{ExpectedTokenEpoch: 3})
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	_, err = s.Start(ctx, startCmd, ref, input)
	issued = requireRuntimeError(t, err, 409, "secret_already_issued")
	if !reflect.DeepEqual(issued.Details, x.AttemptStatus) {
		t.Fatal("rotation overwrote the original start receipt")
	}
	var safe bool
	err = db.QueryRowContext(ctx, `SELECT count(*)=3 AND bool_and(
		request_key ~ '^[0-9a-f]{64}$' AND outcome - 'tokenEpoch' = '{}'::jsonb)
		FROM agent_receipts WHERE operation IN ('agent_attempt.start','agent_attempt.rotate')`).Scan(&safe)
	if err != nil || !safe {
		t.Fatalf("expected only key fingerprints and token epochs: %v", err)
	}
	requireInvalidRunToken(t, s, "demo", y.Token)
	requireDelegation(t, s, z.Token, r, ref)
	execRuntimeSQL(t, db, `UPDATE agent_attempts SET token_expires_at=clock_timestamp() WHERE run_id=$1`, r.ID)
	requireInvalidRunToken(t, s, "demo", z.Token)
}

func TestAttemptHeartbeatOnPostgres(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	ref := claim.AttemptRef
	var limit time.Time
	err := db.QueryRowContext(ctx, `UPDATE agent_attempts SET claimed_at=clock_timestamp()-interval '60 seconds'
		WHERE run_id=$1 RETURNING claimed_at+interval '90 seconds'`, r.ID).Scan(&limit)
	if err != nil {
		t.Fatal(err)
	}
	preparing, err := s.Renew(ctx, cmd, ref, agentbiz.RenewInput{HeartbeatSeq: 2})
	if err != nil || preparing.LeaseUntil == nil || !preparing.LeaseUntil.Equal(limit) {
		t.Fatalf("preparation must be bounded by claim time: %+v, %v", preparing, err)
	}
	cmd.IdempotencyKey = uuid.NewString()
	x, err := s.Start(ctx, cmd, ref, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int64{2, 1, 3} {
		cmd.IdempotencyKey = uuid.NewString()
		status, err := s.Renew(ctx, cmd, ref, agentbiz.RenewInput{HeartbeatSeq: seq})
		if err != nil || status.Status != "running" || status.TokenEpoch != 1 || status.LeaseUntil == nil ||
			(seq <= 2 && !status.LeaseUntil.Equal(limit)) || (seq == 3 && !status.LeaseUntil.After(limit)) {
			t.Fatalf("wrong expiry for heartbeat %d: %+v, %v", seq, status, err)
		}
	}
	requireDelegation(t, s, x.Token, r, ref)
	// Reduce the absolute deadline below the current lease and R TTL.
	var deadline time.Time
	err = db.QueryRowContext(ctx, `UPDATE agent_runs SET deadline_at=clock_timestamp()+interval '15 seconds'
		WHERE id=$1 RETURNING deadline_at`, r.ID).Scan(&deadline)
	if err != nil {
		t.Fatal(err)
	}
	cmd.IdempotencyKey = uuid.NewString()
	renewed, err := s.Renew(ctx, cmd, ref, agentbiz.RenewInput{HeartbeatSeq: 4})
	if err != nil || renewed.LeaseUntil == nil || !renewed.LeaseUntil.Equal(deadline) {
		t.Fatalf("renewed beyond deadline: %+v, %v", renewed, err)
	}
	cmd.IdempotencyKey = uuid.NewString()
	y, err := s.RotateRunToken(ctx, cmd, ref, agentbiz.RotateTokenInput{ExpectedTokenEpoch: 1})
	if err != nil || !y.TokenExpiresAt.Equal(deadline) {
		t.Fatalf("R expiry did not respect the deadline: %v", err)
	}
}

func TestAttemptPrepareTimeoutOnPostgres(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	execRuntimeSQL(t, db, `UPDATE agent_attempts SET claimed_at=clock_timestamp()-interval '91 seconds' WHERE run_id=$1`, r.ID)
	_, err := s.Start(ctx, cmd, claim.AttemptRef, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})
	requireRuntimeError(t, err, 409, "lease_lost")
	var status, reason string
	err = db.QueryRowContext(ctx, `SELECT r.status,a.release_reason FROM agent_runs r JOIN agent_attempts a ON a.run_id=r.id
		WHERE r.id=$1 AND a.released_at IS NOT NULL AND a.started_at IS NULL AND a.token_digest IS NULL`, r.ID).Scan(&status, &reason)
	if err != nil || status != "queued" || reason != "prepare_timeout" {
		t.Fatalf("preparation expiry failed to requeue: %q %q %v", status, reason, err)
	}
}

func TestAttemptAccessRevokedOnPostgres(t *testing.T) {
	for _, action := range []string{"authenticate", "inspect", "rotate"} {
		t.Run(action, func(t *testing.T) { testAttemptRevocation(t, action) })
	}
}

func testAttemptRevocation(t *testing.T, action string) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	ref := claim.AttemptRef
	x, err := s.Start(ctx, cmd, ref, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})
	if err != nil {
		t.Fatal(err)
	}
	execRuntimeSQL(t, db, `DELETE FROM project_members WHERE tenant_id='demo' AND project_id=$1 AND member_id=$2`,
		r.ProjectID, r.AgentID)
	forged, _ := newRunToken(ref)
	requireInvalidRunToken(t, s, "demo", forged)
	var active bool
	err = db.QueryRowContext(ctx, `SELECT released_at IS NULL FROM agent_attempts WHERE run_id=$1`, r.ID).Scan(&active)
	if err != nil || !active {
		t.Fatalf("wrong secret must not change the attempt: %v", err)
	}
	switch action {
	case "authenticate":
		requireInvalidRunToken(t, s, "demo", x.Token)
	case "inspect":
		status, err := s.Inspect(ctx, cmd, ref)
		if err != nil || !status.Stop || status.LeaseUntil != nil || status.DeadlineAt != nil {
			t.Fatalf("lost access must signal stop: %+v, %v", status, err)
		}
	case "rotate":
		cmd.IdempotencyKey = uuid.NewString()
		_, err = s.RotateRunToken(ctx, cmd, ref, agentbiz.RotateTokenInput{ExpectedTokenEpoch: 1})
		requireRuntimeError(t, err, 403, "access_revoked")
	}
	var retired bool
	err = db.QueryRowContext(ctx, `SELECT released_at IS NOT NULL AND token_digest IS NULL AND token_expires_at IS NULL
		FROM agent_attempts WHERE run_id=$1`, r.ID).Scan(&retired)
	if err != nil || !retired {
		t.Fatalf("revocation did not commit before denial: %v", err)
	}
	execRuntimeSQL(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ('demo',$1,$2,'editor')`, r.ProjectID, r.AgentID)
	requireInvalidRunToken(t, s, "demo", x.Token)
	cmd.IdempotencyKey = uuid.NewString()
	_, err = s.Renew(ctx, cmd, ref, agentbiz.RenewInput{HeartbeatSeq: 1})
	requireRuntimeError(t, err, 409, "lease_lost")
}
