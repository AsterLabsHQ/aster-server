package jobs_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func beginLeaseTx(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestLeaseTransactionalClaimRenewAndRetire(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if err := pgfixture.SeedDemo(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(db, jobs.Policy{LeaseDuration: time.Hour})
	key := jobs.Key{Queue: "lease_test", TenantID: "demo", ScopeID: "p", ID: "transaction"}
	tx := beginLeaseTx(t, db)
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if late, err := store.ClaimTx(ctx, tx, key, now); err != nil || late != nil {
		t.Fatalf("past deadline admitted a claim: %v, %v", late, err)
	}
	firstLimit := now.Add(time.Minute)
	initial, err := store.ClaimTx(ctx, tx, key, firstLimit)
	if err != nil || initial == nil || !initial.LeasedUntil.Equal(firstLimit) {
		t.Fatalf("claim deadline: %v, %v", initial, err)
	}
	if duplicate, err := store.ClaimTx(ctx, tx, key, time.Time{}); err != nil || duplicate != nil {
		t.Fatalf("duplicate claim: %v, %v", duplicate, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	tx = beginLeaseTx(t, db)
	current, err := store.ClaimTx(ctx, tx, key, firstLimit)
	if err != nil || current == nil || current.Token == initial.Token {
		t.Fatalf("claim after rollback: %v, %v", current, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx = beginLeaseTx(t, db)
	if _, err := store.RenewTx(ctx, tx, current, now); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("past heartbeat deadline: %v", err)
	}
	nextLimit := firstLimit.Add(time.Minute)
	if got, err := store.RenewTx(ctx, tx, current, nextLimit); err != nil || !got.Equal(nextLimit) {
		t.Fatalf("renewal deadline: %v, %v", got, err)
	}
	if err := store.RetireTx(ctx, tx, current); err != nil {
		t.Fatal(err)
	}
	if err := store.Fence(ctx, tx, current); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("revoked lease passed fence: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	tx = beginLeaseTx(t, db)
	var expiry time.Time
	if err := tx.QueryRowContext(ctx, `SELECT leased_until FROM background_job_leases WHERE lease_token=$1`, current.Token).Scan(&expiry); err != nil || !expiry.Equal(firstLimit) {
		t.Fatalf("renewal or retirement escaped rollback: %v, %v", expiry, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE background_job_leases SET leased_until=clock_timestamp() WHERE lease_token=$1`, current.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RenewTx(ctx, tx, current, nextLimit); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("expired owner renewed: %v", err)
	}
	if err := store.Complete(ctx, tx, current); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("expired owner completed: %v", err)
	}
	if err := store.RetireTx(ctx, tx, current); err != nil {
		t.Fatalf("retire exact expired owner: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestSettleTxRemovesOnlyTerminalGenerationAndKeepsDeadLetters(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if err := pgfixture.SeedDemo(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(db, jobs.Policy{})
	key := jobs.Key{Queue: "lease_test", TenantID: "demo", ScopeID: "p", ID: "generation"}
	retry, err := store.Claim(ctx, key)
	if err != nil || retry == nil {
		t.Fatalf("claim: %v, %v", retry, err)
	}
	if failure, err := store.Fail(ctx, retry, "timeout"); err != nil || failure.NextAttemptAt == nil {
		t.Fatalf("backoff: %v, %v", failure, err)
	}
	tx := beginLeaseTx(t, db)
	if err := store.RetireTx(ctx, tx, retry); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("old token retired unowned retry: %v", err)
	}
	if err := store.RetireTx(ctx, tx, &jobs.Lease{Key: key}); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("empty token retired unowned retry: %v", err)
	}
	if err := jobs.SettleTx(ctx, tx, key); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	tx = beginLeaseTx(t, db)
	if pending, err := store.ClaimTx(ctx, tx, key, time.Time{}); err != nil || pending != nil {
		t.Fatalf("rollback lost backoff: %v, %v", pending, err)
	}
	other := key
	other.ScopeID = "other"
	active, err := store.ClaimTx(ctx, tx, other, time.Time{})
	if err != nil || active == nil {
		t.Fatalf("parallel scope: %v, %v", active, err)
	}
	for range 2 {
		if err := jobs.SettleTx(ctx, tx, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Fence(ctx, tx, active); err != nil {
		t.Fatalf("affected another scope: %v", err)
	}
	if err := jobs.SettleTx(ctx, tx, other); err != nil {
		t.Fatal(err)
	}
	if err := store.Fence(ctx, tx, active); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("terminal owner retained authority: %v", err)
	}
	dead := key
	dead.ID = "dead"
	owner, err := store.ClaimTx(ctx, tx, dead, time.Time{})
	if err != nil || owner == nil {
		t.Fatalf("dead-letter claim: %v, %v", owner, err)
	}
	final := jobs.NewStore(db, jobs.Policy{MaxAttempts: 1})
	if failure, err := final.FailTx(ctx, tx, owner, "exhausted"); err != nil || !failure.Blocked {
		t.Fatalf("dead letter: %v, %v", failure, err)
	}
	if err := jobs.SettleTx(ctx, tx, dead); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var total, blocked int
	err = db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE blocked_at IS NOT NULL AND
		job_key='dead' AND failure_code='exhausted' AND attempts=1) FROM background_job_leases
		WHERE queue_kind='lease_test' AND tenant_id='demo'`).Scan(&total, &blocked)
	if err != nil || total != 1 || blocked != 1 {
		t.Fatalf("settled rows: total %d dead letters %d: %v", total, blocked, err)
	}
}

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
	if _, err := first.RenewTx(ctx, tx, original, time.Time{}); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale renewal: %v", err)
	}
	if err := first.RetireTx(ctx, tx, original); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale retirement: %v", err)
	}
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
	// The interval is also the SQL deadline. Allow a real PostgreSQL round
	// trip under load, while still requiring renewal well before lease expiry.
	store := jobs.NewStore(db, jobs.Policy{LeaseDuration: 15 * time.Second, HeartbeatInterval: 500 * time.Millisecond, MaxAttempts: 2})
	key := jobs.Key{Queue: "lease_test", TenantID: "demo", ScopeID: "p", ID: "heartbeat"}
	// Reserve a separate observer before Claim warms the worker connection.
	// Polling must not force the first heartbeat to dial and authenticate.
	observer, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	lease, err := store.Claim(ctx, key)
	if err != nil || lease == nil {
		t.Fatalf("claim: %v, %v", lease, err)
	}
	deadline := func() time.Time {
		t.Helper()
		var at time.Time
		if err := observer.QueryRowContext(ctx, `SELECT leased_until FROM background_job_leases WHERE lease_token = $1`, lease.Token).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	initial := deadline()
	heartbeatCtx, stop := store.KeepAlive(ctx, lease)
	defer stop()
	expiry := time.After(3 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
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
