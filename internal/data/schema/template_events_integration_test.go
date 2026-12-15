package schema

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

func checkTemplateEvents(t *testing.T, f upgradeFixture, role string) {
	t.Helper()
	ctx, login := t.Context(), f.logins[role]
	kind, scope := "project", DemoProjectID
	if role == sampleRole {
		kind, scope = "sample", "item/1"
		checkTemplateOrigins(t, login)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	begin := func() *platformdb.ManagedTx {
		t.Helper()
		tx, err := platformdb.BeginManaged(ctx, login, nil)
		must(err)
		t.Cleanup(func() { tx.Rollback() })
		return tx
	}
	// Serialize before looking up the receipt so READ COMMITTED sees the
	// winner's response. The scope ID contains the complete resource path.
	receipt := func(tx *platformdb.ManagedTx, id, request string) (response string, conflict bool) {
		t.Helper()
		args := []any{DemoTenantID, kind, scope, DemoMemberID, id}
		_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
			jsonb_build_array($1::text,$2::text,$3::text,'member',$4::text,'sample.create',$5::text)::text,0))`, args...)
		must(err)
		hash := sha256.Sum256([]byte(request))
		err = tx.QueryRowContext(ctx, `SELECT response->>'id', request_hash <> $6 FROM idempotency_keys
			WHERE (tenant_id,scope_kind,scope_id,actor_kind,actor_id,operation,key)
			= ($1,$2,$3,'member',$4,'sample.create',$5)`, append(args, hash[:])...).Scan(&response, &conflict)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
				(tenant_id,scope_kind,scope_id,actor_kind,actor_id,operation,key,request_hash,response)
				VALUES ($1,$2,$3,'member',$4,'sample.create',$5,$6,jsonb_build_object('id',$5::text))`, append(args, hash[:])...)
		}
		must(err)
		return response, conflict
	}
	appendEvent := func(tx *platformdb.ManagedTx, id string) {
		t.Helper()
		now := time.Now().UTC()
		if role != sampleRole {
			must(outbox.AppendProjectAuditAndOutboxTx(ctx, tx.Tx, outbox.ProjectAuditAndOutboxEntry{
				EventID: id, TenantID: DemoTenantID, ProjectID: DemoProjectID,
				ActorMemberID: DemoMemberID, RequestID: id, EventType: "work_item.updated",
				ResourceType: "work_item", ResourceID: "relay-test", SchemaVersion: 1,
				Details: []byte(`{}`), Payload: []byte(`{}`), OccurredAt: now,
			}))
			return
		}
		if response, conflict := receipt(tx, id, id); response != "" || conflict {
			t.Fatalf("unexpected existing receipt for %s", id)
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO sample_items VALUES ($1)", id)
		must(err)
		must(outbox.AppendAuditTx(ctx, tx.Tx, outbox.AuditEntry{
			EventID: id, TenantID: DemoTenantID, ScopeKind: kind, ScopeID: scope,
			ActorKind: "member", ActorID: DemoMemberID, RequestID: id, EventType: "sample.created",
			ResourceType: "item", ResourceID: id, ResourceRevision: 1,
			Details: []byte(`{}`), PrivateChanges: []byte(`[]`), OccurredAt: now,
		}))
		must(outbox.AppendOutboxTx(ctx, tx.Tx, outbox.OutboxEntry{
			EventID: id, TenantID: DemoTenantID, ScopeKind: kind, ScopeID: scope,
			EventType: "sample.created", SchemaVersion: 1, Payload: []byte(`{}`), OccurredAt: now,
		}))
	}

	// The earlier insert commits second. Its batch must ignore the row
	// rolled back to the savepoint without leaving a gap in the stream.
	first := begin()
	appendEvent(first, "early")
	var queued bool
	must(first.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM event_relay_queue WHERE event_id='early')").Scan(&queued))
	if queued {
		t.Fatal("relay enqueued before commit tail")
	}
	_, err := first.ExecContext(ctx, "SAVEPOINT before_discard")
	must(err)
	appendEvent(first, "discard")
	_, err = first.ExecContext(ctx, "ROLLBACK TO before_discard")
	must(err)
	appendEvent(first, "next")
	second := begin()
	appendEvent(second, "late")
	must(second.Commit())
	must(first.Commit())
	f.assert(`SELECT a.position < b.position FROM event_outbox a, event_outbox b
		WHERE a.event_id = 'early' AND b.event_id = 'late'`)

	// Fail after allocation, then retry the identical command and receipt.
	f.exec("ALTER TABLE event_relay_queue ADD CONSTRAINT reject_retry CHECK (event_id <> 'retry')")
	failed := begin()
	appendEvent(failed, "retry")
	if err := failed.Commit(); err == nil || !strings.Contains(err.Error(), "reject_retry") {
		t.Fatalf("expected commit-tail constraint failure, got %v", err)
	}
	f.assert(`SELECT NOT EXISTS (SELECT FROM audit_events WHERE id IN ('retry','discard'))
		AND NOT EXISTS (SELECT FROM event_outbox WHERE event_id IN ('retry','discard'))
		AND NOT EXISTS (SELECT FROM event_relay_queue WHERE event_id IN ('retry','discard'))
		AND last_sequence = 3 FROM event_relay_streams WHERE (tenant_id,scope_kind,scope_id) = ($1,$2,$3)`,
		DemoTenantID, kind, scope)
	if role == sampleRole {
		f.assert(`SELECT NOT EXISTS (SELECT FROM sample_items WHERE id IN ('retry','discard'))
			AND NOT EXISTS (SELECT FROM idempotency_keys WHERE key IN ('retry','discard'))`)
	}
	f.exec("ALTER TABLE event_relay_queue DROP CONSTRAINT reject_retry")
	retry := begin()
	appendEvent(retry, "retry")
	must(retry.Commit())
	if role == sampleRole {
		replay := begin()
		if response, conflict := receipt(replay, "retry", "retry"); response != "retry" || conflict {
			t.Fatalf("receipt replay: %q, conflict=%t", response, conflict)
		}
		if _, conflict := receipt(replay, "retry", "changed"); !conflict {
			t.Fatal("same key accepted a different request")
		}
		must(replay.Rollback())
		f.assert(`SELECT count(*) = 4 FROM sample_items i JOIN idempotency_keys k ON k.key = i.id
			JOIN audit_events a ON a.id = i.id JOIN event_outbox o ON o.event_id = a.id
			WHERE k.expires_at IS NULL AND a.scope_kind = 'sample' AND a.scope_id = o.scope_id
			AND a.private_changes = '[]' AND a.resource_revision = 1`)
	}

	relay := outbox.NewService(platformdb.NewTxManager(login))
	stale, err := relay.LeaseEventRelay(ctx)
	must(err)
	if stale == nil || stale.Event.EventID != "late" {
		t.Fatalf("first lease = %+v", stale)
	}
	if next, err := relay.LeaseEventRelay(ctx); err != nil || next != nil {
		t.Fatalf("leased past pending head: %+v, %v", next, err)
	}
	f.exec("UPDATE event_relay_queue SET available_at = '-infinity' WHERE event_id = 'late'")
	for i, id := range []string{"late", "early", "next", "retry"} {
		lease, err := relay.LeaseEventRelay(ctx)
		must(err)
		if lease == nil || lease.Event.EventID != id || lease.Event.Sequence != int64(i+1) ||
			lease.Event.ScopeKind != kind || lease.Event.ScopeID != scope {
			t.Fatalf("expected %s at %d, got %+v", id, i+1, lease)
		}
		must(lease.Event.Validate())
		if i == 0 {
			if ok, err := relay.CompleteEventRelay(ctx, *stale); err != nil || ok || lease.Attempt != 2 {
				t.Fatalf("stale completion = %v, %v, new attempt = %d", ok, err, lease.Attempt)
			}
		}
		if ok, err := relay.CompleteEventRelay(ctx, *lease); err != nil || !ok {
			t.Fatalf("complete %s: %v, %v", id, ok, err)
		}
	}
}

func checkTemplateOrigins(t *testing.T, login *sql.DB) {
	t.Helper()
	ctx := t.Context()
	tx, err := platformdb.BeginManaged(ctx, login, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, tc := range []struct {
		id, actor, origin, run string
		eligible               bool
	}{
		{"user", "member", "", "", true},
		{"independent", "system", "timer", "", true},
		{"direct", "automation_run", "", "", false},
		{"derived", "system", "automation", "", false},
		{"cause", "system", "", "run", false},
		{"sync", "cross_space_sync_job", "", "", false},
		{"derived-sync", "system", "cross_space", "", false},
	} {
		entry := outbox.AuditEntry{
			EventID: tc.id, TenantID: DemoTenantID, ScopeKind: "sample", ScopeID: "item",
			ActorKind: tc.actor, ActorID: "actor", OriginKind: tc.origin, RequestID: tc.id,
			EventType: "sample.created", ResourceType: "item", ResourceID: tc.id,
			Details: []byte(`{}`), OccurredAt: time.Now(),
		}
		if tc.origin != "" {
			entry.OriginID = "source"
		}
		if tc.run != "" {
			entry.CausedByAutomationProjectID, entry.CausedByAutomationRunID = "upstream", tc.run
		}
		if err := outbox.AppendAuditTx(ctx, tx.Tx, entry); err != nil {
			t.Fatal(err)
		}
		var eligible bool
		err := tx.QueryRowContext(ctx, "SELECT "+outbox.GenericEventOriginSQL+" FROM audit_events audit WHERE id=$1", tc.id).Scan(&eligible)
		if err != nil || eligible != tc.eligible {
			t.Fatalf("%s eligible = %v, %v", tc.id, eligible, err)
		}
	}
	for _, id := range []string{"missing", "user"} {
		err := outbox.AppendOutboxTx(ctx, tx.Tx, outbox.OutboxEntry{
			EventID: id, TenantID: DemoTenantID, ScopeKind: "sample", ScopeID: "another-item",
			EventType: "sample.created", SchemaVersion: 1, Payload: []byte(`{}`), OccurredAt: time.Now(),
		})
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("outbox without matching audit %s: %v", id, err)
		}
	}
}
