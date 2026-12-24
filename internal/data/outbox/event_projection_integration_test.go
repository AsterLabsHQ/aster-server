package outbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

const activityConsumer = "scope-activity-v1"

func seedBrokerProjectionHistory(t *testing.T, db *sql.DB, events ...eventbusbiz.Event) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	for _, event := range events {
		_, err := tx.ExecContext(ctx, `INSERT INTO event_relay_streams (tenant_id,scope_kind,scope_id,last_sequence) VALUES ($1,$2,$3,$4)
			ON CONFLICT (tenant_id,scope_kind,scope_id) DO UPDATE
			SET last_sequence=GREATEST(event_relay_streams.last_sequence, EXCLUDED.last_sequence)`,
			event.TenantID, event.ScopeKind, event.ScopeID, event.Sequence)
		must(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO event_relay_queue
			(tenant_id,scope_kind,scope_id,stream_sequence,event_id,event_type,schema_version,occurred_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, event.TenantID, event.ScopeKind, event.ScopeID, event.Sequence,
			event.EventID, event.Type, event.SchemaVersion, event.OccurredAt)
		must(t, err)
	}
	must(t, tx.Commit())
}

func TestBrokerEventProjectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := outbox.NewService(platformdb.NewTxManager(db))
	newer := eventbusbiz.Event{EventID: "event-11", TenantID: "tenant-a", ScopeKind: eventbusbiz.ProjectScope, ScopeID: "project-a",
		Type: "work_item.created", SchemaVersion: 1, Sequence: 11, OccurredAt: time.Date(2026, 3, 4, 5, 6, 7, 45000, time.UTC)}
	latest := newer
	latest.EventID, latest.Sequence, latest.Type = "event-14", 14, "work_item.updated"
	late := newer
	late.EventID, late.Sequence, late.OccurredAt = "event-7", 7, newer.OccurredAt.Add(-time.Minute)
	seedBrokerProjectionHistory(t, db, newer, latest, late)

	assertCount := func(event eventbusbiz.Event, wantCount, wantLatest int64) {
		t.Helper()
		var count, latest int64
		must(t, db.QueryRowContext(ctx, `SELECT event_count,latest_sequence FROM event_projection_counts
			WHERE (consumer,tenant_id,scope_kind,scope_id,event_type)=($1,$2,$3,$4,$5)`,
			activityConsumer, event.TenantID, event.ScopeKind, event.ScopeID, event.Type).Scan(&count, &latest))
		if count != wantCount || latest != wantLatest {
			t.Fatalf("%s/%s/%s count=%d latest=%d; want %d/%d", event.TenantID, event.ScopeKind, event.Type, count, latest, wantCount, wantLatest)
		}
	}
	assertInbox := func(tenantID string, expected int) {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_projection_inbox WHERE consumer=$1 AND tenant_id=$2`,
			activityConsumer, tenantID).Scan(&count))
		if count != expected {
			t.Fatalf("inbox for %s has %d events, want %d", tenantID, count, expected)
		}
	}

	for _, event := range []eventbusbiz.Event{newer, latest, late, late} {
		must(t, events.ProjectBrokerEvent(ctx, event))
	}
	sameInstant := newer
	sameInstant.OccurredAt = newer.OccurredAt.In(time.FixedZone("UTC+08", 8*60*60))
	must(t, events.ProjectBrokerEvent(ctx, sameInstant))
	assertCount(newer, 2, 11)
	assertCount(latest, 1, 14)
	assertInbox(newer.TenantID, 3)

	// Multiple processes can receive the same event after offset replay.
	concurrent := newer
	concurrent.EventID, concurrent.Sequence = "event-13", 13
	seedBrokerProjectionHistory(t, db, concurrent)
	const concurrentDeliveries = 6
	results := make(chan error, concurrentDeliveries)
	for range concurrentDeliveries {
		go func() { results <- events.ProjectBrokerEvent(ctx, concurrent) }()
	}
	for range concurrentDeliveries {
		must(t, <-results)
	}
	assertCount(newer, 3, 13)
	assertInbox(newer.TenantID, 4)

	for _, mutate := range []func(*eventbusbiz.Event){
		func(event *eventbusbiz.Event) { event.EventID = "sequence-collision" },
		func(event *eventbusbiz.Event) { event.Type = "work_item.updated" },
		func(event *eventbusbiz.Event) { event.SchemaVersion++ },
		func(event *eventbusbiz.Event) { event.OccurredAt = event.OccurredAt.Add(time.Microsecond) },
		func(event *eventbusbiz.Event) { event.Sequence++ },
		func(event *eventbusbiz.Event) { event.ScopeID = "renumbered-project" },
	} {
		conflicting := newer
		mutate(&conflicting)
		if err := events.ProjectBrokerEvent(ctx, conflicting); !errors.Is(err, eventbus.ErrBrokerEventOutsideHistory) {
			t.Fatalf("expected mismatch against authoritative history for %+v, got %v", conflicting, err)
		}
	}
	assertCount(newer, 3, 13)
	assertCount(latest, 1, 14)
	assertInbox(newer.TenantID, 4)

	otherTenant := newer
	otherTenant.TenantID, otherTenant.EventID = "tenant-b", "tenant-b-event-11"
	otherScopeKind := newer
	otherScopeKind.ScopeKind, otherScopeKind.Type = eventbusbiz.SpaceScope, "space.settings_updated"
	seedBrokerProjectionHistory(t, db, otherTenant, otherScopeKind)
	must(t, events.ProjectBrokerEvent(ctx, otherTenant))
	must(t, events.ProjectBrokerEvent(ctx, otherScopeKind))
	must(t, events.ProjectBrokerEvent(ctx, otherScopeKind))
	must(t, events.ProjectBrokerEvent(ctx, newer))
	conflictingSpace := otherScopeKind
	conflictingSpace.ScopeID = "renumbered-space"
	if err := events.ProjectBrokerEvent(ctx, conflictingSpace); !errors.Is(err, eventbus.ErrBrokerEventOutsideHistory) {
		t.Fatalf("expected mismatch against authoritative space history, got %v", err)
	}
	assertCount(otherTenant, 1, 11)
	assertCount(otherScopeKind, 1, 11)
	assertCount(newer, 3, 13)
	assertInbox(otherTenant.TenantID, 1)
	assertInbox(newer.TenantID, 5)

	failing := newer
	failing.EventID, failing.Sequence = "event-50", 50
	seedBrokerProjectionHistory(t, db, failing)
	_, err := db.ExecContext(ctx, `ALTER TABLE event_projection_counts ADD CONSTRAINT test_fail_projection CHECK (latest_sequence <> 50)`)
	must(t, err)
	if err := events.ProjectBrokerEvent(ctx, failing); err == nil {
		t.Fatal("expected the projection update to fail")
	}
	assertCount(newer, 3, 13)
	assertInbox(newer.TenantID, 5)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_projection_counts DROP CONSTRAINT test_fail_projection`)
	must(t, err)
	must(t, events.ProjectBrokerEvent(ctx, failing))
	assertCount(newer, 4, 50)
	assertInbox(newer.TenantID, 6)
}

func TestBrokerEventProjectionRejectsOtherHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := outbox.NewService(platformdb.NewTxManager(db))
	current := eventbusbiz.Event{EventID: "after-recovery", TenantID: "recovered-tenant", ScopeKind: eventbusbiz.ProjectScope,
		ScopeID: "recovered-project", Sequence: 13, Type: "work_item.created", SchemaVersion: 1,
		OccurredAt: time.Date(2026, 3, 4, 5, 6, 7, 45000, time.UTC)}
	old := current
	old.EventID = "before-recovery"
	seedBrokerProjectionHistory(t, db, current)
	assertProjectionRows := func(wantInbox, wantCounts int) {
		t.Helper()
		var inbox, counts int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM event_projection_inbox WHERE (consumer,tenant_id)=($1,$2)),
			(SELECT count(*) FROM event_projection_counts WHERE (consumer,tenant_id)=($1,$2))`,
			activityConsumer, current.TenantID).Scan(&inbox, &counts))
		if inbox != wantInbox || counts != wantCounts {
			t.Fatalf("projection rows inbox/counts = %d/%d, want %d/%d", inbox, counts, wantInbox, wantCounts)
		}
	}
	for _, event := range []eventbusbiz.Event{
		old,
		{EventID: current.EventID, TenantID: "other-tenant", ScopeKind: current.ScopeKind, ScopeID: current.ScopeID,
			Sequence: current.Sequence, Type: current.Type, SchemaVersion: current.SchemaVersion, OccurredAt: current.OccurredAt},
	} {
		if err := events.ProjectBrokerEvent(ctx, event); !errors.Is(err, eventbus.ErrBrokerEventOutsideHistory) {
			t.Fatalf("noncanonical event was not rejected before projection: %v", err)
		}
	}
	assertProjectionRows(0, 0)
	must(t, events.ProjectBrokerEvent(ctx, current))
	must(t, events.ProjectBrokerEvent(ctx, current))
	if err := events.ProjectBrokerEvent(ctx, old); !errors.Is(err, eventbus.ErrBrokerEventOutsideHistory) {
		t.Fatalf("old branch fell through to a projection inbox conflict: %v", err)
	}
	assertProjectionRows(1, 1)
	var inboxID string
	var inboxSequence, count, latest int64
	must(t, db.QueryRowContext(ctx, `SELECT i.event_id,i.sequence,c.event_count,c.latest_sequence FROM event_projection_inbox i
		JOIN event_projection_counts c USING (consumer,tenant_id,scope_kind,scope_id,event_type)
		WHERE (i.consumer,i.tenant_id)=($1,$2)`, activityConsumer, current.TenantID).
		Scan(&inboxID, &inboxSequence, &count, &latest))
	if inboxID != current.EventID || inboxSequence != current.Sequence || count != 1 || latest != current.Sequence {
		t.Fatalf("canonical replay changed persistent activity: %q/%d count=%d latest=%d", inboxID, inboxSequence, count, latest)
	}

	// A restored legacy inbox can still disagree with authoritative history.
	stale := current
	stale.EventID, stale.Sequence = "stale-projection", current.Sequence+1
	_, err := db.ExecContext(ctx, `INSERT INTO event_projection_inbox
		(consumer,tenant_id,event_id,scope_kind,scope_id,sequence,event_type,schema_version,occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, activityConsumer, stale.TenantID, stale.EventID, stale.ScopeKind,
		stale.ScopeID, stale.Sequence, stale.Type, stale.SchemaVersion, stale.OccurredAt)
	must(t, err)
	next := stale
	next.EventID = "canonical-after-stale-projection"
	seedBrokerProjectionHistory(t, db, next)
	if err := events.ProjectBrokerEvent(ctx, next); !errors.Is(err, eventbus.ErrBrokerEventConflict) {
		t.Fatalf("expected a canonical source event to detect stale durable projection state, got %v", err)
	}
	assertProjectionRows(2, 1)
	var after int64
	must(t, db.QueryRowContext(ctx, `SELECT event_count FROM event_projection_counts WHERE (consumer,tenant_id)=($1,$2)`,
		activityConsumer, current.TenantID).Scan(&after))
	if after != count {
		t.Fatalf("projection conflict advanced count from %d to %d", count, after)
	}
}

func TestBrokerEventQuarantineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := outbox.NewService(platformdb.NewTxManager(db))
	const stream = "ones.domain-events.v1"
	must(t, events.QuarantineBrokerEvent(ctx, stream, 0, 17, "invalid_envelope"))
	must(t, events.QuarantineBrokerEvent(ctx, stream, 0, 17, "invalid_key"))
	must(t, events.QuarantineBrokerEvent(ctx, stream, 1, 17, "identity_conflict"))
	must(t, events.QuarantineBrokerEvent(ctx, stream, 1, 18, "outside_history"))
	must(t, events.QuarantineBrokerEvent(ctx, stream, 1, 18, "identity_conflict"))
	for _, invalid := range []struct {
		stream    string
		partition int32
		offset    int64
		reason    string
	}{
		{stream, 0, 18, "unapproved_error_detail"},
		{stream, -1, 18, "invalid_envelope"},
		{stream, 0, -1, "invalid_envelope"},
		{"..", 0, 18, "invalid_envelope"},
	} {
		if err := events.QuarantineBrokerEvent(ctx, invalid.stream, invalid.partition, invalid.offset, invalid.reason); err == nil {
			t.Fatalf("quarantine accepted invalid coordinates or reason: %+v", invalid)
		}
	}
	var reason string
	must(t, db.QueryRowContext(ctx, `SELECT reason FROM event_projection_quarantine
		WHERE (consumer,stream,partition,offset_id)=($1,$2,0,17)`, activityConsumer, stream).Scan(&reason))
	if reason != "invalid_envelope" {
		t.Fatalf("retry replaced the original quarantine reason with %q", reason)
	}
	must(t, db.QueryRowContext(ctx, `SELECT reason FROM event_projection_quarantine
		WHERE (consumer,stream,partition,offset_id)=($1,$2,1,18)`, activityConsumer, stream).Scan(&reason))
	if reason != "outside_history" {
		t.Fatalf("history quarantine reason was not retained: %q", reason)
	}
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_projection_quarantine WHERE (consumer,stream)=($1,$2)`, activityConsumer, stream).Scan(&count))
	if count != 3 {
		t.Fatalf("expected three quarantined offsets by partition, got %d", count)
	}
	inspection, err := events.InspectEventPipeline(ctx, stream)
	must(t, err)
	wantReasons := outbox.EventProjectionQuarantineCounts{InvalidEnvelope: 1, IdentityConflict: 1, OutsideHistory: 1}
	if inspection.Projection.QuarantinedEvents != 3 || inspection.Projection.Reasons != wantReasons {
		t.Fatalf("history quarantine not represented in pipeline diagnostics: %+v", inspection.Projection)
	}
}

func TestConsumerProjectorInboxOffsetsAndRetryRollbackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := outbox.NewService(platformdb.NewTxManager(db))
	const consumer = "work-item-status-spans-v1"

	ev := eventbusbiz.Event{
		EventID: "consumer-ev-1", TenantID: "tenant-c", ScopeKind: eventbusbiz.ProjectScope, ScopeID: "project-c",
		Type: "work_item.created", SchemaVersion: 1, Sequence: 1,
		OccurredAt: time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC),
	}
	seedBrokerProjectionHistory(t, db, ev)
	_, err := db.ExecContext(ctx, `INSERT INTO event_outbox
		(event_id, tenant_id, project_id, event_type, schema_version, payload, occurred_at, customer_visible)
		VALUES ($1, $2, $3, $4, 1, '{"resource":{"type":"work_item","id":"01961409-0ed9-720a-902a-100000000001","revision":1},"data":{"status":"todo","statusCategory":"todo"}}'::jsonb, $5, false)`,
		ev.EventID, ev.TenantID, ev.ScopeID, ev.Type, ev.OccurredAt)
	must(t, err)

	source := eventbusbiz.BrokerSource{
		ClusterID: "cluster-1",
		TopicID:   "01961409-0ed9-720a-902a-100000000099",
		Topic:     "ones.domain-events.v1",
		GroupID:   "insights-status-spans",
	}

	// Handler failure must roll back both inbox and partition offset so retries succeed.
	calls := 0
	failOnce := true
	var gotPayload string
	projector := events.NewConsumerProjector(consumer, func(_ context.Context, _ *sql.Tx, _ eventbusbiz.Event, payload json.RawMessage) error {
		calls++
		gotPayload = string(payload)
		if failOnce {
			failOnce = false
			return errors.New("transient projection failure")
		}
		return nil
	})

	record := eventbusbiz.BrokerRecord{Source: source, Partition: 0, Offset: 10, Event: ev}
	if _, err := projector.ApplyBrokerRecord(ctx, record); err == nil {
		t.Fatal("expected first attempt to fail and roll back")
	}
	if reason, err := projector.ApplyBrokerRecord(ctx, record); err != nil || reason != "" {
		t.Fatalf("retry failed: reason=%q err=%v", reason, err)
	}
	// Replay at same offset and via ProjectBrokerEvent must be idempotent.
	if reason, err := projector.ApplyBrokerRecord(ctx, record); err != nil || reason != "" {
		t.Fatalf("offset replay failed: reason=%q err=%v", reason, err)
	}
	must(t, projector.ProjectBrokerEvent(ctx, ev))
	if calls != 2 || gotPayload == "" {
		t.Fatalf("calls=%d payload=%q, want 2 calls and non-empty outbox payload", calls, gotPayload)
	}
	must(t, projector.CheckBrokerOffsets(ctx, source, map[int32]int64{0: 11}))
	if err := projector.CheckBrokerOffsets(ctx, source, map[int32]int64{0: 12}); !errors.Is(err, eventbusbiz.ErrBrokerOffsetAhead) {
		t.Fatalf("expected ErrBrokerOffsetAhead, got %v", err)
	}
}
