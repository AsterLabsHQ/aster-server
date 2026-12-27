package agent

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
)

func requireRetired(t *testing.T, db *sql.DB, r agentbiz.Run) {
	t.Helper()
	var retired bool
	err := db.QueryRowContext(t.Context(), `SELECT released_at IS NOT NULL AND token_digest IS NULL AND token_expires_at IS NULL
		AND NOT EXISTS(SELECT FROM background_job_leases WHERE queue_kind='agent_run' AND tenant_id='demo' AND job_key=$1::text)
		FROM agent_attempts WHERE run_id=$1::uuid AND attempt=1`, r.ID).Scan(&retired)
	if err != nil || !retired {
		t.Fatalf("release incomplete: %v", err)
	}
}

func TestRuntimeRotationReleasesOnlyHeldAttempts(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	started, err := s.Start(ctx, cmd, claim.AttemptRef, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})
	if err != nil {
		t.Fatal(err)
	}
	next := anotherTask(t, s, r.AgentID)
	admin := manualRunCommand(t, "demo", "producer")
	admin.IdempotencyKey = uuid.NewString()
	issued, err := s.RotateRuntime(ctx, admin, cmd.Subject.RuntimeID(), 2)
	if err != nil {
		t.Fatal(err)
	}
	requireRunState(t, s, r, "cancelled", "runtime_rotated", 1)
	requireRetired(t, db, r)
	requireInvalidRunToken(t, s, "demo", started.Token)
	requireRunState(t, s, next, "queued", "", 0)
	cmd = registerControl(t, s, issued)
	if claimForTest(t, s, cmd).RunID != next.ID {
		t.Fatal("rotation lost pending work")
	}
	queued := anotherTask(t, s, r.AgentID)
	if _, err = s.RevokeRuntime(ctx, admin, issued.ID, issued.Revision); err != nil {
		t.Fatal(err)
	}
	requireRunState(t, s, next, "cancelled", "runtime_revoked", 1)
	requireRetired(t, db, next)
	requireRunState(t, s, queued, "cancelled", "runtime_revoked", 0)
}

func TestExpiredRuntimeCannotResurrectWork(t *testing.T) {
	for _, method := range []string{"sweep", "rotate"} {
		t.Run(method, func(t *testing.T) {
			db, s, cmd, r := newControlFixture(t)
			claimForTest(t, s, cmd)
			next := anotherTask(t, s, r.AgentID)
			execRuntimeSQL(t, db, `UPDATE agent_runtimes SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id='demo'`)
			if method == "sweep" {
				requireCleanup(t, s, 2)
			} else {
				admin := manualRunCommand(t, "demo", "producer")
				if _, err := s.RotateRuntime(t.Context(), admin, cmd.Subject.RuntimeID(), 2); err != nil {
					t.Fatal(err)
				}
			}
			requireRunState(t, s, r, "cancelled", "runtime_revoked", 1)
			requireRetired(t, db, r)
			requireRunState(t, s, next, "cancelled", "runtime_revoked", 0)
		})
	}
}

func TestExecutionCapsOnlyShortenAndConfigStaysPinned(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	claim := claimForTest(t, s, cmd)
	admin := manualRunCommand(t, "demo", "producer")
	admin.IdempotencyKey = uuid.NewString()
	cfg := testConfig()
	cfg.ExpectedRevision = 1
	cfg.RuntimeID = cmd.Subject.RuntimeID()
	cfg.Instructions = "下次执行才可见"
	cfg.MaxSeconds = 600
	if _, err := s.Publish(ctx, admin, r.AgentID, cfg); err != nil {
		t.Fatal(err)
	}
	var first time.Time
	if err := db.QueryRowContext(ctx, `SELECT claimed_at FROM agent_attempts WHERE run_id=$1`, r.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	check := func(seconds int) {
		t.Helper()
		got, err := s.Inspect(ctx, cmd, claim.AttemptRef)
		if err != nil || got.Stop || got.DeadlineAt == nil || !got.DeadlineAt.Equal(first.Add(time.Duration(seconds)*time.Second)) {
			t.Fatalf("deadline not pinned at %d: %+v %v", seconds, got, err)
		}
	}
	check(600)
	for i, secs := range []int{120, 3600} {
		admin.IdempotencyKey = uuid.NewString()
		if _, err := s.SetLimits(ctx, admin, agentbiz.LimitsInput{ExpectedRevision: int64(i + 1), MaxParallel: 1, MaxSeconds: secs}); err != nil {
			t.Fatal(err)
		}
		check(120)
	}
	x, err := s.Start(ctx, cmd, claim.AttemptRef, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})
	if err != nil || x.Config.Instructions != testConfig().Instructions || x.Instruction != r.Instruction {
		t.Fatalf("config or instruction changed: %v", err)
	}
}

func TestClaimChecksBothParticipantsAndCapabilities(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET last_seen_at=clock_timestamp()-interval '46 seconds' WHERE tenant_id='demo'`)
	_, err := s.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})
	requireRuntimeError(t, err, 409, "runtime_offline")
	for _, tools := range [][]string{{"ask_human"}, {"ask_human", "record_read"}} {
		cmd.IdempotencyKey = uuid.NewString()
		if _, err = s.Register(ctx, cmd, agentbiz.RegisterInput{ProtocolVersion: 1, Profiles: []string{"codex-test"}, Models: []string{"test-1.0"}, Tools: tools}); err != nil {
			t.Fatal(err)
		}
		if len(tools) == 2 {
			execRuntimeSQL(t, db, `UPDATE project_members SET role='viewer' WHERE tenant_id='demo' AND project_id=$1 AND member_id='producer'`, r.ProjectID)
		}
		cmd.IdempotencyKey = uuid.NewString()
		if got, err := s.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey}); err != nil || got != nil {
			t.Fatalf("unexpected claim: %+v %v", got, err)
		}
		if len(tools) == 1 {
			requireRunState(t, s, r, "queued", "", 0)
		}
	}
	requireRunState(t, s, r, "cancelled", "access_revoked", 0)
}

func TestMentionInitiatorDowngradeStopsAttempt(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	execRuntimeSQL(t, db, `UPDATE agent_runs SET ready_at=clock_timestamp()+interval '1 day' WHERE id=$1`, r.ID)
	comment := uuid.Must(uuid.NewV7()).String()
	execRuntimeSQL(t, db, `INSERT INTO record_comments(tenant_id,project_id,record_id,id,author_member_id,body)
		VALUES('demo',$1,$2,$3,'producer','核对镜头')`, r.ProjectID, r.RecordID, comment)
	execRuntimeSQL(t, db, `INSERT INTO record_comment_mentions(tenant_id,project_id,record_id,comment_id,member_id,first_mentioned_revision)
		VALUES('demo',$1,$2,$3,$4,1)`, r.ProjectID, r.RecordID, comment, r.AgentID)
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		return s.ApplyWorkItemEventTx(ctx, tx, agentbiz.WorkItemEvent{TenantID: "demo", ProjectID: r.ProjectID, RecordID: r.RecordID,
			Kind: "mention", EventID: uuid.NewString(), TriggeredBy: "producer", CommentID: comment, CommentRevision: 1, Added: []string{r.AgentID}})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Editing a comment without removing its mention preserves the delegation.
	execRuntimeSQL(t, db, `UPDATE record_comments SET revision=2 WHERE id=$1`, comment)
	c := claimForTest(t, s, cmd)
	execRuntimeSQL(t, db, `UPDATE project_members SET role='viewer'
		WHERE tenant_id='demo' AND project_id=$1 AND member_id='producer'`, r.ProjectID)
	_, err = s.Start(ctx, cmd, c.AttemptRef, agentbiz.StartInput{ConfigDigest: c.ConfigDigest})
	requireRuntimeError(t, err, 403, "access_revoked")
	requireRunState(t, s, agentbiz.Run{ID: c.RunID, ProjectID: c.ProjectID}, "cancelled", "access_revoked", 1)
}

func TestAssignmentWithdrawalRetiresStartedAttempt(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	execRuntimeSQL(t, db, `UPDATE agent_runs SET ready_at=clock_timestamp()+interval '1 day' WHERE id=$1`, r.ID)
	execRuntimeSQL(t, db, `INSERT INTO record_assignees(tenant_id,project_id,record_id,member_id) VALUES('demo',$1,$2,$3)`, r.ProjectID, r.RecordID, r.AgentID)
	admin := manualRunCommand(t, "demo", "producer")
	work, err := s.StartRun(ctx, admin, r.ProjectID, r.RecordID, agentbiz.StartRunInput{AgentID: r.AgentID, Mode: "execute", Instruction: "独立复核镜头"})
	if err != nil {
		t.Fatal(err)
	}
	c := claimForTest(t, s, cmd)
	x, err := s.Start(ctx, cmd, c.AttemptRef, agentbiz.StartInput{ConfigDigest: c.ConfigDigest})
	if err != nil {
		t.Fatal(err)
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM record_assignees WHERE tenant_id='demo' AND project_id=$1 AND record_id=$2`, r.ProjectID, r.RecordID); err != nil {
			return err
		}
		return s.ApplyWorkItemEventTx(ctx, tx, agentbiz.WorkItemEvent{TenantID: "demo", ProjectID: r.ProjectID, RecordID: r.RecordID, Kind: "assignment"})
	})
	if err != nil {
		t.Fatal(err)
	}
	requireRunState(t, s, work, "cancelled", "source_removed", 1)
	requireRetired(t, db, work)
	requireInvalidRunToken(t, s, "demo", x.Token)
	requireRunState(t, s, r, "queued", "", 0)
}
