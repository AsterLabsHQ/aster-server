package agent

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func newRegistrationFixture(t *testing.T) (*sql.DB, *Service, agentbiz.Command, agentbiz.RuntimeCommand, agentbiz.RegisterInput) {
	t.Helper()
	db, admin := newAdminFixture(t)
	s := NewService(platformdb.NewTxManager(db))
	issued, err := s.IssueRuntime(t.Context(), admin, agentbiz.IssueInput{Name: "Test machine"})
	if err != nil {
		t.Fatal(err)
	}
	sub, epoch, err := s.ResolveRuntimeToken(t.Context(), admin.Subject.TenantID(), issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	cmd := agentbiz.RuntimeCommand{Subject: sub, KeyEpoch: epoch, InstanceID: uuid.NewString(), IdempotencyKey: "registration-key"}
	in := agentbiz.RegisterInput{ProtocolVersion: 1, Profiles: []string{"local", "alternate"}, Models: []string{"test-1.0"}}
	return db, s, admin, cmd, in
}

func TestRegistrationBindsOneInstancePerKeyEpoch(t *testing.T) {
	ctx := t.Context()
	db, s, admin, cmd, in := newRegistrationFixture(t)
	_, err := s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{})
	requireRuntimeError(t, err, 409, "register_required")
	other := cmd
	other.InstanceID = uuid.NewString()
	type registration struct {
		cmd agentbiz.RuntimeCommand
		got agentbiz.Registration
		err error
	}
	results := make(chan registration, 2)
	for _, request := range []agentbiz.RuntimeCommand{cmd, other} {
		go func() {
			got, err := s.Register(ctx, request, in)
			results <- registration{request, got, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || first.got.RuntimeID != cmd.Subject.RuntimeID() || first.got.KeyEpoch != cmd.KeyEpoch ||
		first.got.HeartbeatSeconds != 15 || first.got.LeaseSeconds != 45 {
		t.Fatalf("registration: %+v, %v", first.got, first.err)
	}
	requireRuntimeError(t, second.err, 409, "instance_mismatch")
	_, err = s.Heartbeat(ctx, second.cmd, agentbiz.HeartbeatInput{})
	requireRuntimeError(t, err, 409, "instance_mismatch")

	cmd = first.cmd
	in.Profiles = []string{"alternate", "local"}
	replayed, err := s.Register(ctx, cmd, in)
	if err != nil || replayed != first.got {
		t.Fatalf("registration replay: %+v, %v", replayed, err)
	}
	updated := in
	updated.Models = []string{"test-2.0"}
	_, err = s.Register(ctx, cmd, updated)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	update := cmd
	update.IdempotencyKey = "new-capabilities"
	if _, err = s.Register(ctx, update, updated); err != nil {
		t.Fatal(err)
	}
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET last_seen_at=now()-interval '46 seconds'`)
	if _, err = s.Register(ctx, cmd, in); err != nil {
		t.Fatal(err)
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		_, err := s.lockBinding(ctx, tx, cmd, true)
		requireRuntimeError(t, err, 409, "runtime_offline")
		got, err := s.lockBinding(ctx, tx, cmd, false)
		if err == nil && !slices.Equal(got.Models, updated.Models) {
			t.Error("delayed replay overwrote the latest capabilities")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	admin.IdempotencyKey = "rotate-registration"
	rotated, err := s.RotateRuntime(ctx, admin, first.got.RuntimeID, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Register(ctx, cmd, in)
	requireRuntimeError(t, err, 403, "runtime_revoked")
	_, err = s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{})
	requireRuntimeError(t, err, 403, "runtime_revoked")
	cmd = second.cmd
	cmd.Subject, cmd.KeyEpoch, err = s.ResolveRuntimeToken(ctx, admin.Subject.TenantID(), rotated.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Register(ctx, cmd, in); err != nil || got.KeyEpoch != 2 {
		t.Fatalf("new epoch should permit a new instance: %+v, %v", got, err)
	}
	admin.IdempotencyKey = "revoke-registration"
	if _, err := s.RevokeRuntime(ctx, admin, first.got.RuntimeID, rotated.Revision); err != nil {
		t.Fatal(err)
	}
	_, err = s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{})
	requireRuntimeError(t, err, 403, "runtime_revoked")
}

func TestRegistrationRejectsInvalidAuthorityOrCapabilities(t *testing.T) {
	ctx := t.Context()
	db, s, admin, cmd, in := newRegistrationFixture(t)
	bad := cmd
	bad.Subject = admin.Subject
	_, err := s.Register(ctx, bad, in)
	requireRuntimeError(t, err, 403, "runtime_revoked")
	bad.Subject, err = authz.NewRuntimeSubject("demo", cmd.Subject.RuntimeID())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Register(ctx, bad, in)
	requireRuntimeError(t, err, 403, "runtime_revoked")
	bad = cmd
	bad.InstanceID = uuid.Nil.String()
	_, err = s.Register(ctx, bad, in)
	requireRuntimeError(t, err, 400, "invalid_instance_id")
	bad = cmd
	bad.IdempotencyKey = ""
	_, err = s.Register(ctx, bad, in)
	requireRuntimeError(t, err, 400, "invalid_idempotency_key")
	_, err = s.Register(ctx, cmd, agentbiz.RegisterInput{ProtocolVersion: 2})
	requireRuntimeError(t, err, 422, "unsupported_protocol")
	for _, names := range [][]string{nil, {"a", "a"}, {"art1_secret"}, {"--param"}, make([]string, 65)} {
		invalid := in
		invalid.Models = names
		_, err = s.Register(ctx, cmd, invalid)
		requireRuntimeError(t, err, 400, "invalid_capabilities")
	}
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET expires_at=now()-interval '1 second'`)
	_, err = s.Register(ctx, cmd, in)
	requireRuntimeError(t, err, 403, "runtime_revoked")
}

func TestMachineHeartbeatDeduplication(t *testing.T) {
	ctx := t.Context()
	db, s, _, cmd, in := newRegistrationFixture(t)
	if _, err := s.Register(ctx, cmd, in); err != nil {
		t.Fatal(err)
	}
	ref := agentbiz.AttemptRef{ProjectID: "unknown", RunID: "019b76da-a801-7a87-858d-5ed207400123", Attempt: 1}
	_, err := s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{Attempts: []agentbiz.AttemptRef{ref, ref}})
	requireRuntimeError(t, err, 400, "invalid_attempt")
	_, err = s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{Attempts: []agentbiz.AttemptRef{{}}})
	requireRuntimeError(t, err, 400, "invalid_attempt")
	cmd.IdempotencyKey = "pulse-key"
	report := agentbiz.HeartbeatInput{Attempts: []agentbiz.AttemptRef{ref}}
	for i := range 2 {
		if i == 1 {
			execRuntimeSQL(t, db, `UPDATE agent_runtimes SET last_seen_at=now()-interval '1 hour'`)
		}
		hb, err := s.Heartbeat(ctx, cmd, report)
		if err != nil || !slices.Equal(hb.Stop, report.Attempts) {
			t.Fatalf("unrecognized attempt must stop: %+v, %v", hb.Stop, err)
		}
	}
	_, err = s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{})
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	var stale bool
	var history string
	if err := db.QueryRowContext(ctx, `SELECT last_seen_at<now()-interval '45 seconds',heartbeat_keys::text
		FROM agent_runtimes`).Scan(&stale, &history); err != nil || !stale || strings.Contains(history, cmd.IdempotencyKey) {
		t.Fatalf("replay refreshed last_seen_at or leaked a key: %v", err)
	}
	for range 18 {
		cmd.IdempotencyKey = uuid.NewString()
		got, err := s.Heartbeat(ctx, cmd, agentbiz.HeartbeatInput{})
		if err != nil || got.Stop == nil || len(got.Stop) != 0 {
			t.Fatalf("new pulse: %+v, %v", got, err)
		}
	}
	var bounded bool
	if err := db.QueryRowContext(ctx, `SELECT last_seen_at>now()-interval '45 seconds'
		AND jsonb_array_length(heartbeat_keys)=16
		AND NOT EXISTS (SELECT FROM agent_receipts WHERE operation='agent_runtime.heartbeat')
		FROM agent_runtimes`).Scan(&bounded); err != nil || !bounded {
		t.Fatalf("machine pulse did not update a bounded retry history: %v", err)
	}
}

func TestMachineHeartbeatCannotRenewOrRestoreAnAttempt(t *testing.T) {
	_, s, cmd, _ := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	wrong := claim.AttemptRef
	wrong.Attempt++
	report := agentbiz.HeartbeatInput{Attempts: []agentbiz.AttemptRef{claim.AttemptRef, wrong}}
	got, err := s.Heartbeat(ctx, cmd, report)
	if err != nil || !slices.Equal(got.Stop, []agentbiz.AttemptRef{wrong}) {
		t.Fatalf("expected only the unmatched attempt to stop: %+v, %v", got, err)
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		a, err := s.lockAttempt(ctx, tx, cmd, claim.AttemptRef)
		if err != nil {
			return err
		}
		if !a.lease.LeasedUntil.Equal(claim.LeaseUntil) || a.heartbeatSeq != 0 {
			t.Error("machine pulse renewed an attempt")
		}
		return s.leases.RetireTx(ctx, tx, &a.lease)
	})
	if err != nil {
		t.Fatal(err)
	}
	// A repeated machine pulse must see the lost lease even before cleanup.
	got, err = s.Heartbeat(ctx, cmd, report)
	if err != nil || len(got.Stop) != 2 || !slices.Contains(got.Stop, claim.AttemptRef) || !slices.Contains(got.Stop, wrong) {
		t.Fatalf("replay hid a stop instruction: %+v, %v", got, err)
	}
	status, err := s.Inspect(ctx, cmd, claim.AttemptRef)
	if err != nil || !status.Stop {
		t.Fatalf("reported attempt regained its lease: %+v, %v", status, err)
	}
}
