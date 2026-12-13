package agent

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

func anotherTask(t *testing.T, s *Service, agent string) agentbiz.Run {
	t.Helper()
	human := manualRunCommand(t, "demo", "producer")
	human.IdempotencyKey = uuid.NewString()
	r, err := s.StartRun(t.Context(), human, runProjectID, runRecordID, agentbiz.StartRunInput{AgentID: agent, Instruction: "对照分镜核对连续性"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestClaimLastSlotAcrossReplicas(t *testing.T) {
	for _, level := range []string{"tenant", "agent", "same key"} {
		t.Run(level, func(t *testing.T) {
			db, s, cmd, r := newControlFixture(t)
			ctx := t.Context()
			other := cmd
			other.IdempotencyKey = uuid.NewString()
			switch level {
			case "tenant":
				// Distinct machines, agents and queue heads must contend on one tenant limit.
				admin := manualRunCommand(t, "demo", "producer")
				admin.IdempotencyKey = uuid.NewString()
				_, err := s.SetLimits(ctx, admin, agentbiz.LimitsInput{ExpectedRevision: 1, MaxParallel: 1, MaxSeconds: 3600})
				if err != nil {
					t.Fatal(err)
				}
				issued, err := s.IssueRuntime(ctx, admin, agentbiz.IssueInput{Name: "second-machine"})
				if err != nil {
					t.Fatal(err)
				}
				other = registerControl(t, s, issued)
				execRuntimeSQL(t, db, `INSERT INTO tenant_members(tenant_id,id,kind,name) VALUES('demo','editorbot','agent','校对')`)
				execRuntimeSQL(t, db, `INSERT INTO project_members(tenant_id,project_id,member_id,role) VALUES('demo',$1,'editorbot','editor')`, runProjectID)
				cfg := testConfig()
				cfg.RuntimeID = issued.ID
				if _, err = s.Publish(ctx, admin, "editorbot", cfg); err != nil {
					t.Fatal(err)
				}
				anotherTask(t, s, "editorbot")
			case "agent":
				anotherTask(t, s, r.AgentID)
			case "same key":
				other = cmd
				anotherTask(t, s, r.AgentID)
				execRuntimeSQL(t, db, `UPDATE agents SET max_parallel=2 WHERE tenant_id='demo'`)
			}

			gate := make(chan struct{})
			type reply struct {
				claim *agentbiz.ClaimResult
				err   error
			}
			results := make(chan reply, 2)
			for _, c := range []agentbiz.RuntimeCommand{cmd, other} {
				replica := NewService(platformdb.NewTxManager(db))
				go func() {
					<-gate
					got, err := replica.Claim(ctx, c, agentbiz.ClaimInput{ClaimKey: c.IdempotencyKey})
					results <- reply{got, err}
				}()
			}
			close(gate)
			a, b := <-results, <-results
			if a.err != nil || b.err != nil {
				t.Fatalf("claim errors: %v / %v", a.err, b.err)
			}
			if level == "same key" {
				if a.claim == nil || b.claim == nil || a.claim.AttemptRef != b.claim.AttemptRef || !a.claim.LeaseUntil.Equal(b.claim.LeaseUntil) {
					t.Fatalf("retry dispatched twice: %+v / %+v", a.claim, b.claim)
				}
			} else if (a.claim == nil) == (b.claim == nil) {
				t.Fatalf("expected exactly one winner: %+v / %+v", a.claim, b.claim)
			}
			var active, queued, attempts int
			err := db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE status='claimed'), count(*) FILTER(WHERE status='queued'),
				(SELECT count(*) FROM agent_attempts) FROM agent_runs`).Scan(&active, &queued, &attempts)
			if err != nil || active != 1 || queued != 1 || attempts != 1 {
				t.Fatalf("active=%d queued=%d attempts=%d err=%v", active, queued, attempts, err)
			}
		})
	}
}

func requireRunState(t *testing.T, s *Service, r agentbiz.Run, status, reason string, attempt int) {
	t.Helper()
	got, err := s.Run(t.Context(), manualRunCommand(t, "demo", "producer").Subject, r.ProjectID, r.ID)
	if err != nil || got.Status != status || got.Reason != reason || got.Attempt != attempt || got.LastSeq != got.Revision {
		t.Fatalf("run state=%s reason=%s attempt=%d seq=%d rev=%d, %v", got.Status, got.Reason, got.Attempt, got.LastSeq, got.Revision, err)
	}
}

func requireCleanup(t *testing.T, s *Service, want int64) {
	t.Helper()
	if n, err := s.CleanupExpiredAgentRuns(t.Context()); err != nil || n != want {
		t.Fatalf("cleanup=%d want=%d err=%v", n, want, err)
	}
}

func expireLease(t *testing.T, db *sql.DB, r agentbiz.Run) {
	t.Helper()
	execRuntimeSQL(t, db, `UPDATE background_job_leases SET leased_until=clock_timestamp()-interval '1 second'
		WHERE tenant_id='demo' AND queue_kind='agent_run' AND job_key=$1`, r.ID)
}

func TestClaimBusyAndExpiredAreDistinct(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	key := runLeaseKey("demo", r.ProjectID, r.ID)
	var busy *jobs.Lease
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var err error
		busy, err = s.leases.ClaimTx(ctx, tx, key, time.Time{})
		return err
	})
	if err != nil || busy == nil {
		t.Fatalf("hold lease: %v", err)
	}
	checkEmpty := func() {
		t.Helper()
		cmd.IdempotencyKey = uuid.NewString()
		if c, err := s.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey}); err != nil || c != nil {
			t.Fatalf("unexpected claim %+v %v", c, err)
		}
	}
	checkEmpty()
	requireRunState(t, s, r, "queued", "", 0)
	var untouched bool
	if err = db.QueryRowContext(ctx, `SELECT deadline_at IS NULL FROM agent_runs WHERE id=$1`, r.ID).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("busy poll consumed execution budget: %v", err)
	}
	// A requeued run may have expired during backoff. ClaimTx returns nil
	// in both cases and neither outcome may remove the other owner's row.
	execRuntimeSQL(t, db, `UPDATE agent_runs SET created_at=now()-interval '2 hours',attempt=1,
		deadline_at=now()-interval '1 minute' WHERE id=$1`, r.ID)
	checkEmpty()
	requireRunState(t, s, r, "failed", "deadline_exceeded", 1)
	if err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error { return s.leases.Fence(ctx, tx, busy) }); err != nil {
		t.Fatal(err)
	}
}

func TestClaimRequeueAndFencing(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	ctx := t.Context()
	first, err := s.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})
	if err != nil || first == nil {
		t.Fatalf("first claim: %v", err)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			execRuntimeSQL(t, db, `UPDATE agent_runs SET ready_at=clock_timestamp() WHERE id=$1`, r.ID)
			current := claimForTest(t, s, cmd)
			if current.Attempt != attempt || !current.DeadlineAt.Equal(first.DeadlineAt) {
				t.Fatalf("reclaim: %+v", current)
			}
			_, err = s.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})
			requireRuntimeError(t, err, 409, "stale_claim")
			_, err = s.Renew(ctx, cmd, first.AttemptRef, agentbiz.RenewInput{HeartbeatSeq: 500})
			requireRuntimeError(t, err, 409, "lease_lost")
			_, err = s.Start(ctx, cmd, first.AttemptRef, agentbiz.StartInput{ConfigDigest: first.ConfigDigest})
			requireRuntimeError(t, err, 409, "lease_lost")
			if got, err := s.Inspect(ctx, cmd, current.AttemptRef); err != nil || got.Stop || got.Status != "claimed" {
				t.Fatalf("stale request damaged current lease: %+v %v", got, err)
			}
		}
		expireLease(t, db, r)
		requireCleanup(t, s, 1)
		requireCleanup(t, s, 0)
		if attempt < 3 {
			requireRunState(t, s, r, "queued", "lease_lost", attempt)
			retry := cmd
			retry.IdempotencyKey = uuid.NewString()
			if got, err := s.Claim(ctx, retry, agentbiz.ClaimInput{ClaimKey: retry.IdempotencyKey}); err != nil || got != nil {
				t.Fatalf("ignored backoff: %+v %v", got, err)
			}
		}
	}
	requireRunState(t, s, r, "failed", "claim_exhausted", 3)
}

func TestClaimStartedLossSuspendsAndInvalidatesToken(t *testing.T) {
	db, s, cmd, r := newControlFixture(t)
	claim := claimForTest(t, s, cmd)
	x, err := s.Start(t.Context(), cmd, claim.AttemptRef, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})
	if err != nil {
		t.Fatal(err)
	}
	expireLease(t, db, r)
	requireInvalidRunToken(t, s, "demo", x.Token)
	requireCleanup(t, s, 1)
	requireRunState(t, s, r, "suspended", "lease_lost", 1)
	requireCleanup(t, s, 0)
	if got, err := s.Claim(t.Context(), cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey}); err != nil || got != nil {
		t.Fatalf("auto-restarted lost process: %+v %v", got, err)
	}
	next := anotherTask(t, s, r.AgentID)
	if claimForTest(t, s, cmd).RunID != next.ID {
		t.Fatal("suspended process did not free the slot")
	}
}
