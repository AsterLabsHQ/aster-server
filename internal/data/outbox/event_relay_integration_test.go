package outbox_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestEventRelayQueueOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	transactions := platformdb.NewTxManager(db)
	events := outbox.NewService(transactions)
	const tenantID = schema.DemoTenantID
	const firstProject = schema.DemoProjectID
	const secondProject = "relay-second-project"
	var spaceID string
	must(t, db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, firstProject).Scan(&spaceID))
	_, err := db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, space_id, name) VALUES ($1, $2, $3, 'Second stream')`,
		tenantID, secondProject, spaceID)
	must(t, err)
	when := time.Date(2026, 3, 1, 8, 0, 0, 123456000, time.UTC)
	projectEvent := func(tx *sql.Tx, projectID, eventID string) error {
		return outbox.AppendProjectAuditAndOutboxTx(ctx, tx, outbox.ProjectAuditAndOutboxEntry{
			EventID: eventID, TenantID: tenantID, ProjectID: projectID, ActorMemberID: schema.DemoMemberID,
			RequestID: "relay-test", EventType: "work_item.updated", SchemaVersion: 2,
			ResourceType: "work_item", ResourceID: "private-resource", OccurredAt: when,
			Details: []byte(`{"secret":"audit"}`), Payload: []byte(`{"secret":"payload"}`),
		})
	}
	commitProjectEvent := func(projectID, eventID string) {
		t.Helper()
		must(t, transactions.ReadWrite(ctx, func(tx *sql.Tx) error {
			return projectEvent(tx, projectID, eventID)
		}))
	}
	spaceEvent := func(tx *sql.Tx, eventID string) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_audit_events
			(id, tenant_id, space_id, actor_member_id, request_id, event_type, details, occurred_at)
			VALUES ($1, $2, $3, $4, 'relay-test', 'space.config_copied', '{"secret":"audit"}', $5)`,
			eventID, tenantID, spaceID, schema.DemoMemberID, when); err != nil {
			return err
		}
		return outbox.AppendSpaceEventOutbox(ctx, tx, outbox.SpaceOutboxEntry{
			EventID: eventID, TenantID: tenantID, SpaceID: spaceID, EventType: "space.config_copied",
			SchemaVersion: 2, Payload: []byte(`{"secret":"payload"}`), OccurredAt: when,
		})
	}
	lease := func(kind, scopeID, eventID, eventType string, sequence int64, attempt int) eventbusbiz.Lease {
		t.Helper()
		got, err := events.LeaseEventRelay(ctx)
		must(t, err)
		want := eventbusbiz.Event{EventID: eventID, TenantID: tenantID, ScopeKind: kind, ScopeID: scopeID,
			Type: eventType, SchemaVersion: 2, Sequence: sequence, OccurredAt: when}
		if got == nil || got.Event != want || got.Attempt != attempt || got.Token == "" {
			t.Fatalf("lease for %+v on attempt %d: %+v", want, attempt, got)
		}
		return *got
	}
	assertIdle := func() {
		t.Helper()
		got, err := events.LeaseEventRelay(ctx)
		must(t, err)
		if got != nil {
			t.Fatalf("unexpected eligible lease: %+v", got.Event)
		}
	}
	complete := func(lease eventbusbiz.Lease, want bool) {
		t.Helper()
		changed, err := events.CompleteEventRelay(ctx, lease)
		must(t, err)
		if changed != want {
			t.Fatalf("complete %s returned %t, want %t", lease.Event.EventID, changed, want)
		}
	}
	retry := func(lease eventbusbiz.Lease, want bool) {
		t.Helper()
		changed, err := events.RetryEventRelay(ctx, lease)
		must(t, err)
		if changed != want {
			t.Fatalf("retry %s returned %t, want %t", lease.Event.EventID, changed, want)
		}
	}

	assertIdle()
	first, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer first.Rollback()
	must(t, projectEvent(first.Tx, firstProject, "relay-first-1"))
	must(t, projectEvent(first.Tx, firstProject, "relay-first-2"))
	commitProjectEvent(secondProject, "relay-second-1")
	complete(lease(eventbusbiz.ProjectScope, secondProject, "relay-second-1", "work_item.updated", 1, 1), true)
	assertIdle()
	must(t, first.Commit())

	// The space has the same ID as the first project. Its independent sequence
	// is eligible even while the project's first event is locked by another relay.
	must(t, transactions.ReadWrite(ctx, func(tx *sql.Tx) error {
		return spaceEvent(tx, "relay-first-1")
	}))
	locked, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer locked.Rollback()
	_, err = locked.ExecContext(ctx, `SELECT 1 FROM event_relay_queue WHERE (scope_kind, event_id) = ('project', 'relay-first-1') FOR UPDATE`)
	must(t, err)
	complete(lease(eventbusbiz.SpaceScope, spaceID, "relay-first-1", "space.config_copied", 1, 1), true)
	assertIdle()
	must(t, locked.Commit())

	initial := lease(eventbusbiz.ProjectScope, firstProject, "relay-first-1", "work_item.updated", 1, 1)
	assertIdle()
	var beforeRetry time.Time
	must(t, db.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&beforeRetry))
	retry(initial, true)
	complete(initial, false)
	var deferred bool
	must(t, db.QueryRowContext(ctx, `SELECT available_at > $1 AND lease_token IS NULL FROM event_relay_queue
		WHERE (scope_kind, event_id) = ('project', 'relay-first-1')`, beforeRetry).Scan(&deferred))
	if !deferred {
		t.Fatal("retry did not clear the lease and defer the event")
	}
	_, err = db.ExecContext(ctx, `UPDATE event_relay_queue SET available_at = statement_timestamp() + interval '1 hour'
		WHERE (scope_kind, event_id) = ('project', 'relay-first-1')`)
	must(t, err)
	assertIdle()
	expireHead := func() {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE event_relay_queue SET available_at = statement_timestamp() - interval '1 second'
			WHERE (scope_kind, event_id) = ('project', 'relay-first-1')`)
		must(t, err)
	}
	expireHead()
	retried := lease(eventbusbiz.ProjectScope, firstProject, "relay-first-1", "work_item.updated", 1, 2)
	expireHead()
	complete(retried, false)
	retry(retried, false)
	recovered := lease(eventbusbiz.ProjectScope, firstProject, "relay-first-1", "work_item.updated", 1, 3)
	if initial.Token == retried.Token || retried.Token == recovered.Token {
		t.Fatal("renewed event lease kept its previous token")
	}
	complete(retried, false)
	retry(retried, false)
	complete(recovered, true)
	complete(recovered, false)
	complete(lease(eventbusbiz.ProjectScope, firstProject, "relay-first-2", "work_item.updated", 2, 1), true)

	rolledBack, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer rolledBack.Rollback()
	must(t, projectEvent(rolledBack.Tx, firstProject, "relay-rolled-back"))
	must(t, rolledBack.Rollback())
	assertIdle()
	var rollbackClean bool
	must(t, db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM event_relay_queue WHERE event_id = 'relay-rolled-back')
		AND NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = 'relay-rolled-back')
		AND NOT EXISTS (SELECT 1 FROM audit_events WHERE id = 'relay-rolled-back')`).Scan(&rollbackClean))
	if !rollbackClean {
		t.Fatal("source transaction rollback leaked an event")
	}
	commitProjectEvent(firstProject, "relay-first-3")
	complete(lease(eventbusbiz.ProjectScope, firstProject, "relay-first-3", "work_item.updated", 3, 1), true)
	assertIdle()

	saved, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer saved.Rollback()
	_, err = saved.ExecContext(ctx, `SAVEPOINT discarded_events`)
	must(t, err)
	must(t, projectEvent(saved.Tx, firstProject, "relay-project-discarded"))
	must(t, spaceEvent(saved.Tx, "relay-space-discarded"))
	_, err = saved.ExecContext(ctx, `ROLLBACK TO SAVEPOINT discarded_events`)
	must(t, err)
	must(t, spaceEvent(saved.Tx, "relay-space-retained"))
	assertIdle()
	must(t, saved.Commit())
	complete(lease(eventbusbiz.SpaceScope, spaceID, "relay-space-retained", "space.config_copied", 2, 1), true)
	must(t, db.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM event_relay_queue WHERE event_id IN ('relay-project-discarded', 'relay-space-discarded'))
		AND NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = 'relay-project-discarded')
		AND NOT EXISTS (SELECT 1 FROM space_event_outbox WHERE event_id = 'relay-space-discarded')
		AND NOT EXISTS (SELECT 1 FROM audit_events WHERE id = 'relay-project-discarded')
		AND NOT EXISTS (SELECT 1 FROM space_audit_events WHERE id = 'relay-space-discarded')`).Scan(&rollbackClean))
	if !rollbackClean {
		t.Fatal("savepoint rollback leaked an audit, outbox, or relay entry")
	}

	commitProjectEvent(firstProject, "relay-invalid-head")
	commitProjectEvent(firstProject, "relay-ordered-after-invalid")
	poison := lease(eventbusbiz.ProjectScope, firstProject, "relay-invalid-head", "work_item.updated", 4, 1)
	changed, err := events.BlockEventRelay(ctx, poison)
	must(t, err)
	if !changed {
		t.Fatal("live lease could not block a deterministic invalid head")
	}
	changed, err = events.BlockEventRelay(ctx, poison)
	must(t, err)
	if changed {
		t.Fatal("settled lease could block an event again")
	}
	commitProjectEvent(secondProject, "relay-other-stream-continues")
	complete(lease(eventbusbiz.ProjectScope, secondProject, "relay-other-stream-continues", "work_item.updated", 2, 1), true)
	assertIdle()
	var blocked bool
	must(t, db.QueryRowContext(ctx, `SELECT blocked_at IS NOT NULL AND blocked_reason = 'invalid_metadata' AND lease_token IS NULL
		FROM event_relay_queue WHERE (scope_kind,event_id)=('project','relay-invalid-head')`).Scan(&blocked))
	if !blocked {
		t.Fatal("blocking did not persist inspectable event metadata")
	}
}
