package agent

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
)

func newControlFixture(t *testing.T) (*sql.DB, *Service, agentbiz.RuntimeCommand, agentbiz.Run) {
	t.Helper()
	db, s, admin, in := newManualRunFixture(t)
	ctx := t.Context()
	var runtimeID string
	if err := db.QueryRowContext(ctx, `SELECT id FROM agent_runtimes WHERE tenant_id='demo'`).Scan(&runtimeID); err != nil {
		t.Fatal(err)
	}
	admin.IdempotencyKey = "rotate-runtime"
	issued, err := s.RotateRuntime(ctx, admin, runtimeID, 1)
	if err != nil {
		t.Fatal(err)
	}
	cmd := registerControl(t, s, issued)
	r, err := s.StartRun(ctx, admin, runProjectID, runRecordID, in)
	if err != nil {
		t.Fatal(err)
	}
	return db, s, cmd, r
}

func registerControl(t *testing.T, s *Service, issued agentbiz.IssuedRuntime) agentbiz.RuntimeCommand {
	t.Helper()
	sub, epoch, err := s.ResolveRuntimeToken(t.Context(), "demo", issued.Token)
	if err != nil {
		t.Fatal(err)
	}
	cmd := agentbiz.RuntimeCommand{Subject: sub, KeyEpoch: epoch, InstanceID: uuid.NewString(), RequestID: "control-request", IdempotencyKey: uuid.NewString()}
	_, err = s.Register(t.Context(), cmd, agentbiz.RegisterInput{ProtocolVersion: 1, Profiles: []string{"codex-test"}, Models: []string{"test-1.0"}, Tools: []string{"record_read", "ask_human"}})
	if err != nil {
		t.Fatal(err)
	}
	cmd.IdempotencyKey = uuid.NewString()
	return cmd
}

func claimForTest(t *testing.T, s *Service, cmd agentbiz.RuntimeCommand) agentbiz.ClaimResult {
	t.Helper()
	cmd.IdempotencyKey = uuid.NewString()
	got, err := s.Claim(t.Context(), cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})
	if err != nil || got == nil {
		t.Fatalf("claim: %v, %v", got, err)
	}
	return *got
}
