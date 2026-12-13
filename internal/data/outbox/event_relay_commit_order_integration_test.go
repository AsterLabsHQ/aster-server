package outbox_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestEventRelayAllocatesByCommitOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	service := outbox.NewService(platformdb.NewTxManager(db))
	const earlier, later = "outbox-first-commit-second", "outbox-second-commit-first"

	first, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer first.Rollback()
	appendRelayTestEvent(t, ctx, first.Tx, schema.DemoProjectID, earlier)
	var queued bool
	must(t, first.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_relay_queue WHERE event_id = $1)`, earlier).Scan(&queued))
	if queued {
		t.Fatal("event relay was enqueued in the transaction before its tail")
	}

	second, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer second.Rollback()
	appendRelayTestEvent(t, ctx, second.Tx, schema.DemoProjectID, later)
	must(t, second.Commit())
	var reversed bool
	must(t, first.QueryRowContext(ctx, `SELECT a.position < b.position
		FROM event_outbox a CROSS JOIN event_outbox b WHERE (a.event_id, b.event_id) = ($1, $2)`,
		earlier, later).Scan(&reversed))
	if !reversed {
		t.Fatal("the first transaction did not get the smaller outbox position")
	}
	assertLease := func(eventID string, sequence int64) {
		t.Helper()
		lease, err := service.LeaseEventRelay(ctx)
		must(t, err)
		if lease == nil || lease.Event.EventID != eventID || lease.Event.Sequence != sequence {
			t.Fatalf("expected a lease for %s at sequence %d, got %+v", eventID, sequence, lease)
		}
		completed, err := service.CompleteEventRelay(ctx, *lease)
		must(t, err)
		if !completed {
			t.Fatal("lease completion did not update the event")
		}
	}
	assertLease(later, 1)
	must(t, first.Commit())
	assertLease(earlier, 2)
}

func TestEventRelayLocksStreamsInScopeOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	const tenant, low, high = schema.DemoTenantID, schema.DemoProjectID, "relay-higher-project"
	_, err := db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, space_id, name)
		SELECT tenant_id, $3, space_id, 'Higher stream' FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenant, low, high)
	must(t, err)
	manager := platformdb.NewTxManager(db)
	must(t, manager.ReadWrite(ctx, func(tx *sql.Tx) error {
		for _, projectID := range []string{low, high} {
			sequence, err := outbox.LockProjectStream(ctx, tx, tenant, projectID)
			if err != nil {
				return err
			}
			if sequence != 0 {
				t.Fatalf("new stream %q starts at %d, want 0", projectID, sequence)
			}
		}
		return nil
	}))

	barrier, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer barrier.Rollback()
	var blocker int
	must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM event_relay_streams
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) FOR UPDATE`, tenant, low).Scan(&blocker))

	descending, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer descending.Rollback()
	appendRelayTestEvent(t, ctx, descending.Tx, high, "relay-high-first")
	appendRelayTestEvent(t, ctx, descending.Tx, low, "relay-low-second")
	ascending, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer ascending.Rollback()
	appendRelayTestEvent(t, ctx, ascending.Tx, low, "relay-low-first")
	appendRelayTestEvent(t, ctx, ascending.Tx, high, "relay-high-second")

	descended := make(chan error, 1)
	go func() { descended <- descending.Commit() }()
	pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "INSERT INTO event_relay_streams", descended)
	probe, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer probe.Rollback()
	var unallocated int64
	must(t, probe.QueryRowContext(ctx, `SELECT last_sequence FROM event_relay_streams
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) FOR UPDATE NOWAIT`,
		tenant, high).Scan(&unallocated))
	if unallocated != 0 {
		t.Fatalf("higher scope was allocated before lower scope, head=%d", unallocated)
	}
	must(t, probe.Rollback())
	ascended := make(chan error, 1)
	go func() { ascended <- ascending.Commit() }()
	must(t, barrier.Commit())
	for _, done := range []<-chan error{descended, ascended} {
		select {
		case err := <-done:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	var streams, events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(last_sequence), 0)
		FROM event_relay_streams WHERE tenant_id = $1 AND scope_kind = 'project'
		AND scope_id = ANY($2::text[]) AND last_sequence = 2`, tenant, []string{low, high}).Scan(&streams, &events))
	if streams != 2 || events != 4 {
		t.Fatalf("expected two contiguous events per stream, got %d streams and %d events", streams, events)
	}
}

func appendRelayTestEvent(t *testing.T, ctx context.Context, tx *sql.Tx, projectID, eventID string) {
	t.Helper()
	must(t, outbox.AppendProjectAuditAndOutboxTx(ctx, tx, outbox.ProjectAuditAndOutboxEntry{
		TenantID: schema.DemoTenantID, ProjectID: projectID, EventID: eventID,
		ActorMemberID: schema.DemoMemberID, RequestID: eventID, EventType: "work_item.updated",
		SchemaVersion: 1, ResourceType: "work_item", ResourceID: "relay-test",
		Details: []byte(`{}`), Payload: []byte(`{}`), OccurredAt: time.Now().UTC(),
	}))
}
