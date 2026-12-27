package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

func sampleMessage(id string) eventbusbiz.Message {
	return eventbusbiz.Message{
		ID: id, TenantID: DemoTenantID, Source: "urn:aster:sample",
		Type: "io.aster.sample.item.created.v1", Destination: "aster.sample.v1",
		Subject: "item/1", DataSchema: "urn:aster:schema:sample:ItemCreated:1.0.0",
	}
}

func checkTemplateEvents(t *testing.T, f upgradeFixture, role string) {
	t.Helper()
	ctx, login := t.Context(), f.logins[role]
	standalone := role == sampleRole
	publisher := login
	if standalone {
		checkTemplateOrigins(t, login)
	} else {
		f.activate("aster_relay_runtime")
		publisher = f.logins["aster_relay_runtime"]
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
	// Use a historical instant so defaulting the outbox to now() cannot pass.
	occurredAt := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	appendEvent := func(tx *platformdb.ManagedTx, id string) {
		t.Helper()
		message := sampleMessage(id)
		if !standalone {
			must(outbox.AppendProjectAuditAndOutboxTx(ctx, tx.Tx, outbox.ProjectAuditAndOutboxEntry{
				EventID: id, TenantID: DemoTenantID, ProjectID: DemoProjectID,
				ActorMemberID: DemoMemberID, RequestID: id, EventType: "work_item.updated",
				ResourceType: "work_item", ResourceID: "log-test", SchemaVersion: 1,
				Details: []byte(`{}`), Payload: []byte(`{}`), OccurredAt: occurredAt,
			}))
			message.OccurredAt = occurredAt.Truncate(time.Microsecond)
			must(outbox.AppendMessageTx(tx.Tx, message))
			return
		}
		response, conflict, err := sampleReceipt(ctx, tx.Tx, message.Subject, id, id)
		must(err)
		if response != "" || conflict {
			t.Fatalf("unexpected existing receipt for %s", id)
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO sample_items VALUES ($1)", id)
		must(err)
		must(outbox.AppendAuditTx(ctx, tx.Tx, outbox.AuditEntry{
			EventID: id, TenantID: DemoTenantID, ScopeKind: "sample", ScopeID: message.Subject,
			ActorKind: "member", ActorID: DemoMemberID, RequestID: id, EventType: message.Type,
			ResourceType: "item", ResourceID: id, ResourceRevision: 1,
			Details: []byte(`{}`), PrivateChanges: []byte(`[]`), OccurredAt: occurredAt,
		}))
		must(outbox.AppendAuditMessageTx(ctx, tx.Tx, "sample", message))
	}

	// The earlier insert commits second. Its batch must ignore the row
	// rolled back to the savepoint without leaving a gap in the stream.
	early, discard, next, late, retry := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	first := begin()
	appendEvent(first, early)
	var queued bool
	must(first.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM message_relay_queue WHERE event_id=$1)
		OR EXISTS (SELECT FROM message_outbox WHERE event_id=$1)`, early).Scan(&queued))
	if queued {
		t.Fatal("message enqueued before commit tail")
	}
	if !standalone {
		must(first.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM event_log_positions WHERE event_id=$1)", early).Scan(&queued))
		if queued {
			t.Fatal("log position allocated before commit tail")
		}
	}
	must(platformdb.WithSavepoint(ctx, first.Tx, func() error {
		appendEvent(first, discard)
		return platformdb.ErrRollbackSavepoint
	}))
	appendEvent(first, next)
	second := begin()
	appendEvent(second, late)
	must(second.Commit())
	must(first.Commit())
	if !standalone {
		f.assert(`SELECT a.position < b.position FROM event_outbox a, event_outbox b
			WHERE a.event_id = $1 AND b.event_id = $2`, early, late)
	}

	// Fail after allocation, then retry the identical command and receipt.
	f.exec("ALTER TABLE message_relay_queue ADD CONSTRAINT reject_retry CHECK (stream_sequence <> 4)")
	failed := begin()
	appendEvent(failed, retry)
	if err := failed.Commit(); err == nil || !strings.Contains(err.Error(), "reject_retry") {
		t.Fatalf("expected commit-tail constraint failure, got %v", err)
	}
	f.assert(`SELECT NOT EXISTS (SELECT FROM audit_events WHERE id IN ($1,$2))
		AND NOT EXISTS (SELECT FROM message_outbox WHERE event_id::text IN ($1,$2))
		AND NOT EXISTS (SELECT FROM message_relay_queue WHERE event_id::text IN ($1,$2))
		AND last_sequence = 3 FROM message_relay_streams
		WHERE (tenant_id,source,destination,partition_key) = ($3,'urn:aster:sample','aster.sample.v1',$4)`,
		retry, discard, DemoTenantID, sampleMessage(early).Key())
	if standalone {
		f.assert(`SELECT NOT EXISTS (SELECT FROM sample_items WHERE id IN ($1,$2))
			AND NOT EXISTS (SELECT FROM idempotency_keys WHERE key IN ($1,$2))`, retry, discard)
	} else {
		f.assert(`SELECT NOT EXISTS (SELECT FROM event_outbox WHERE event_id IN ($1,$2))
			AND NOT EXISTS (SELECT FROM event_log_positions WHERE event_id IN ($1,$2))
			AND last_sequence = 3 FROM event_log_streams WHERE (tenant_id,scope_kind,scope_id) = ($3,'project',$4)`,
			retry, discard, DemoTenantID, DemoProjectID)
	}
	f.exec("ALTER TABLE message_relay_queue DROP CONSTRAINT reject_retry")
	retried := begin()
	appendEvent(retried, retry)
	must(retried.Commit())
	if standalone {
		t.Run("receipts", func(t *testing.T) { checkConcurrentReceipts(t, login) })
		f.assert(`SELECT count(*) = 4 FROM sample_items i JOIN idempotency_keys k ON k.key = i.id
			JOIN audit_events a ON a.id = i.id JOIN message_outbox o ON o.event_id::text = a.id
			WHERE k.expires_at IS NULL AND a.scope_kind = 'sample' AND a.scope_id = o.headers->>'ce_subject'
			AND a.private_changes = '[]' AND a.resource_revision = 1 AND (o.headers->>'ce_time')::timestamptz = a.occurred_at`)
	}

	relay := outbox.NewService(platformdb.NewTxManager(publisher))
	stale, err := relay.LeaseMessageRelay(ctx)
	must(err)
	if stale == nil || stale.EventID != late {
		t.Fatalf("first lease = %+v", stale)
	}
	if other, err := relay.LeaseMessageRelay(ctx); err != nil || other != nil {
		t.Fatalf("leased past pending head: %+v, %v", other, err)
	}
	f.exec("UPDATE message_relay_queue SET available_at = '-infinity' WHERE event_id = $1", late)
	for i, id := range []string{late, early, next, retry} {
		if !standalone {
			f.assert(`SELECT p.stream_sequence=$1 AND p.occurred_at=a.occurred_at AND p.outbox_position=o.position
				FROM event_log_positions p JOIN event_outbox o USING (tenant_id,event_id)
				JOIN audit_events a ON a.id=p.event_id
				WHERE p.tenant_id=$2 AND p.scope_kind='project' AND p.scope_id=$3 AND p.event_id=$4`,
				i+1, DemoTenantID, DemoProjectID, id)
		}
		lease, err := relay.LeaseMessageRelay(ctx)
		must(err)
		if lease == nil || lease.EventID != id || lease.StreamSequence != int64(i+1) || lease.PartitionKey != sampleMessage(id).Key() {
			t.Fatalf("expected %s at %d, got %+v", id, i+1, lease)
		}
		must(lease.Validate())
		message, err := eventbusbiz.ParseRecord(lease.Destination, lease.Record)
		must(err)
		if message.Sequence != int64(i+1) || !message.OccurredAt.Equal(occurredAt.Truncate(time.Microsecond)) {
			t.Fatalf("unexpected order or time for %s: %+v", id, message)
		}
		if i == 0 {
			if ok, err := relay.CompleteMessageRelay(ctx, *stale); err != nil || ok || lease.Attempt != 2 {
				t.Fatalf("stale completion = %v, %v, new attempt = %d", ok, err, lease.Attempt)
			}
		}
		if ok, err := relay.CompleteMessageRelay(ctx, *lease); err != nil || !ok {
			t.Fatalf("complete %s: %v, %v", id, ok, err)
		}
	}
}

// Serialize before looking up the receipt so READ COMMITTED sees the
// winner's response. The scope ID contains the complete resource path.
func sampleReceipt(ctx context.Context, tx *sql.Tx, scope, id, request string) (response string, conflict bool, err error) {
	args := []any{DemoTenantID, "sample", scope, DemoMemberID, id}
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		jsonb_build_array($1::text,$2::text,$3::text,'member',$4::text,'sample.create',$5::text)::text,0))`, args...)
	if err != nil {
		return "", false, err
	}
	hash := sha256.Sum256([]byte(request))
	args = append(args, hash[:])
	err = tx.QueryRowContext(ctx, `SELECT response->>'id', request_hash <> $6 FROM idempotency_keys
		WHERE (tenant_id,scope_kind,scope_id,actor_kind,actor_id,operation,key)
		= ($1,$2,$3,'member',$4,'sample.create',$5)`, args...).Scan(&response, &conflict)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
			(tenant_id,scope_kind,scope_id,actor_kind,actor_id,operation,key,request_hash,response)
			VALUES ($1,$2,$3,'member',$4,'sample.create',$5,$6,jsonb_build_object('id',$5::text))`, args...)
	}
	return response, conflict, err
}

func checkConcurrentReceipts(t *testing.T, login *sql.DB) {
	for _, tc := range []struct {
		key, request string
		conflict     bool
	}{
		{"replay", "original", false},
		{"conflict", "changed", true},
	} {
		t.Run(tc.key, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			begin := func() *sql.Tx {
				t.Helper()
				tx, err := login.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { tx.Rollback() })
				return tx
			}
			winner, waiter := begin(), begin()
			if id, conflict, err := sampleReceipt(ctx, winner, "item/1", tc.key, "original"); err != nil || id != "" || conflict {
				t.Fatalf("first receipt: %q, %t, %v", id, conflict, err)
			}
			// Change only scope_id. This must finish before the winner commits.
			if id, conflict, err := sampleReceipt(ctx, waiter, "item/2", tc.key, tc.request); err != nil || id != "" || conflict {
				t.Fatalf("independent scope: %q, %t, %v", id, conflict, err)
			}
			var pid int
			if err := waiter.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			var id string
			var conflict bool
			go func() {
				var err error
				id, conflict, err = sampleReceipt(ctx, waiter, "item/1", tc.key, tc.request)
				done <- err
			}()
			// A unique-index wait without the advisory lock must not pass.
			for {
				var lock string
				err := winner.QueryRowContext(ctx, `SELECT locktype FROM pg_locks
					WHERE pid=$1 AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid))`, pid).Scan(&lock)
				if errors.Is(err, sql.ErrNoRows) {
					select {
					case err := <-done:
						t.Fatalf("receipt returned before winner committed: %v", err)
					case <-time.After(10 * time.Millisecond):
						continue
					}
				}
				if err != nil || lock != "advisory" {
					t.Fatalf("expected advisory lock wait, got %q, %v", lock, err)
				}
				break
			}
			if err := winner.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || id != tc.key || conflict != tc.conflict {
				t.Fatalf("receipt after commit: %q, conflict=%t, %v", id, conflict, err)
			}
		})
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
	user := uuid.NewString()
	for _, tc := range []struct {
		id, actor, origin, run string
		eligible               bool
	}{
		{user, "member", "", "", true},
		{"independent", "system", "timer", "", true},
		{"direct", "automation_run", "", "", false},
		{"derived", "system", "automation", "", false},
		{"cause", "system", "", "run", false},
		{"sync", "cross_space_sync_job", "", "", false},
		{"derived-sync", "system", "cross_space", "", false},
	} {
		entry := outbox.AuditEntry{
			EventID: tc.id, TenantID: DemoTenantID, ScopeKind: "sample", ScopeID: "item/2",
			ActorKind: tc.actor, ActorID: "actor", OriginKind: tc.origin, RequestID: tc.id,
			EventType: sampleMessage(tc.id).Type, ResourceType: "item", ResourceID: tc.id,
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
	// A directly inserted audit must not let Go's zero time reach the relay.
	zero := sampleMessage(uuid.NewString())
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_events
		(id, tenant_id, scope_kind, scope_id, actor_kind, request_id, event_type, resource_type, resource_id, details, occurred_at)
		VALUES ($1, $2, 'sample', $3, 'system', 'zero', $4, 'item', 'zero', '{}', $5)`,
		zero.ID, zero.TenantID, zero.Subject, zero.Type, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{uuid.NewString(), user, zero.ID} {
		err := outbox.AppendAuditMessageTx(ctx, tx.Tx, "sample", sampleMessage(id))
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("message without matching audit %s: %v", id, err)
		}
	}
}
