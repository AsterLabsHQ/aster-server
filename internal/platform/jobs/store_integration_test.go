package jobs_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"ones.local/backend/internal/platform/jobs"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func TestLeaseRestartReclaimsOnceAndRejectsStaleCompletion(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if err := pgfixture.SeedDemo(ctx, db); err != nil {
		t.Fatal(err)
	}
	first, restarted := jobs.NewStore(db, jobs.Policy{}), jobs.NewStore(db, jobs.Policy{})
	key := jobs.Key{Queue: "lease_test", TenantID: "demo", ScopeID: "p", ID: "restart"}
	original, err := first.Claim(ctx, key)
	if err != nil || original == nil {
		t.Fatalf("claim: %v, %v", original, err)
	}
	if duplicate, err := restarted.Claim(ctx, key); duplicate != nil || err != nil {
		t.Fatalf("duplicate claim before expiry: %v, %v", duplicate, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE background_job_leases SET leased_until = clock_timestamp() - interval '1 second' WHERE lease_token = $1`, original.Token); err != nil {
		t.Fatal(err)
	}
	type claim struct {
		lease *jobs.Lease
		err   error
	}
	outcomes := make(chan claim, 2)
	for range 2 {
		go func() {
			lease, err := restarted.Claim(ctx, key)
			outcomes <- claim{lease, err}
		}()
	}
	var current *jobs.Lease
	for range 2 {
		result := <-outcomes
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.lease != nil {
			if current != nil {
				t.Fatal("both replicas reclaimed one job")
			}
			current = result.lease
		}
	}
	if current == nil || original.Token == current.Token {
		t.Fatalf("restart did not issue a fresh ownership token: %#v", current)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := first.Complete(ctx, tx, original); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale completion: %v", err)
	}
	if err := restarted.Complete(ctx, tx, current); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if duplicate, err := first.Claim(ctx, key); duplicate != nil || err != nil {
		t.Fatalf("rolled back completion lost the lease: %v, %v", duplicate, err)
	}
}

func TestLeaseHeartbeatAndDetachedFailureToDLQ(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if err := pgfixture.SeedDemo(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(db, jobs.Policy{LeaseDuration: 15 * time.Second, HeartbeatInterval: 25 * time.Millisecond, MaxAttempts: 2})
	key := jobs.Key{Queue: "lease_test", TenantID: "demo", ScopeID: "p", ID: "heartbeat"}
	lease, err := store.Claim(ctx, key)
	if err != nil || lease == nil {
		t.Fatalf("claim: %v, %v", lease, err)
	}
	deadline := func() time.Time {
		t.Helper()
		var at time.Time
		if err := db.QueryRowContext(ctx, `SELECT leased_until FROM background_job_leases WHERE lease_token = $1`, lease.Token).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	initial := deadline()
	heartbeatCtx, stop := store.KeepAlive(ctx, lease)
	defer stop()
	expiry := time.After(3 * time.Second)
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for !deadline().After(initial) {
		select {
		case <-ticker.C:
		case <-heartbeatCtx.Done():
			t.Fatal(context.Cause(heartbeatCtx))
		case <-expiry:
			t.Fatal("heartbeat did not extend the database lease")
		}
	}
	stop()
	attempt, cancel := context.WithCancel(ctx)
	cancel()
	failure, err := store.Fail(attempt, lease, "attempt_timeout")
	if err != nil || failure.Attempt != 1 || failure.Blocked || failure.NextAttemptAt == nil {
		t.Fatalf("canceled attempt settlement: %#v, %v", failure, err)
	}
	if next, err := store.Claim(ctx, key); next != nil || err != nil {
		t.Fatalf("retry ignored backoff: %v, %v", next, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE background_job_leases SET available_at = clock_timestamp() WHERE job_key = $1`, key.ID); err != nil {
		t.Fatal(err)
	}
	next, err := store.Claim(ctx, key)
	if err != nil || next == nil || next.Attempts != 1 {
		t.Fatalf("retry claim: %#v, %v", next, err)
	}
	failure, err = store.Fail(attempt, next, "attempt_timeout")
	if err != nil || failure.Attempt != 2 || !failure.Blocked || failure.NextAttemptAt != nil {
		t.Fatalf("dead letter result: %#v, %v", failure, err)
	}
	if retry, err := store.Claim(ctx, key); retry != nil || err != nil {
		t.Fatalf("dead letter was reclaimed: %v, %v", retry, err)
	}
}

func TestLeaseDefersExhaustionUntilTerminalTransactionCanCommit(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if err := pgfixture.SeedDemo(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(db, jobs.Policy{MaxAttempts: 1})
	key := jobs.Key{Queue: "lease_test", TenantID: "demo", ScopeID: "p", ID: "defer_terminal"}
	lease, err := store.Claim(ctx, key)
	if err != nil || lease == nil {
		t.Fatalf("claim: %v, %v", lease, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.DeferFinalization(canceled, lease, "attempt_timeout"); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.Claim(ctx, key); pending != nil || err != nil {
		t.Fatalf("terminal retry skipped delay: %v, %v", pending, err)
	}
	makeDue := func() {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE background_job_leases SET available_at=clock_timestamp() WHERE job_key=$1`, key.ID); err != nil {
			t.Fatal(err)
		}
	}
	makeDue()
	pending, err := store.Claim(ctx, key)
	if err != nil || pending == nil || pending.Attempts != 1 || !store.RequiresFinalization(pending) {
		t.Fatalf("expected an attempt-cap lease: %#v, %v", pending, err)
	}
	if err := store.DeferFinalization(canceled, pending, "lock_busy"); err != nil {
		t.Fatal(err)
	}
	makeDue()
	current, err := store.Claim(ctx, key)
	if err != nil || current == nil || current.Attempts != 1 || !store.RequiresFinalization(current) {
		t.Fatalf("finalization retry changed attempt count: %#v, %v", current, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := store.FinalizeTx(ctx, tx, pending); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale owner finalized exhausted work: %v", err)
	}
	if err := store.FinalizeTx(ctx, tx, current); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var blocked bool
	var reason string
	if err := db.QueryRowContext(ctx, `SELECT blocked_at IS NOT NULL, failure_code FROM background_job_leases WHERE job_key=$1`, key.ID).Scan(&blocked, &reason); err != nil {
		t.Fatal(err)
	}
	if !blocked || reason != "attempt_timeout" {
		t.Fatalf("lost finalization status or execution failure: %v, %q", blocked, reason)
	}
	if pending, err := store.Claim(ctx, key); pending != nil || err != nil {
		t.Fatalf("finalized job was re-claimed: %v, %v", pending, err)
	}
}
