package events_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	kernelevents "ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/tools/testworld/pgfixture"
)

func TestInspectEventPipelineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := kernelevents.NewService(platformdb.NewTxManager(db))
	const topic = "inspection.events.v1"
	if _, err := events.InspectEventPipeline(ctx, ".."); err == nil {
		t.Fatal("inspection accepted an invalid topic")
	}
	empty, err := events.InspectEventPipeline(ctx, topic)
	must(t, err)
	if empty.SampledAt.IsZero() || empty.SampledAt.Location() != time.UTC || empty.Relay.PendingEvents != 0 ||
		empty.Relay.OldestPendingOccurredAt != nil || empty.Relay.OldestPendingAgeSeconds != nil ||
		empty.Relay.Heads != (kernelevents.EventRelayHeadCounts{}) || empty.Relay.BlockedHeads == nil ||
		len(empty.Relay.BlockedHeads) != 0 || empty.Projection.Consumer != activityConsumer || empty.Projection.Topic != topic ||
		empty.Projection.QuarantinedEvents != 0 || empty.Projection.Reasons != (kernelevents.EventProjectionQuarantineCounts{}) {
		t.Fatalf("expected an empty inspection with its database timestamp and topic, got %+v", empty)
	}

	oldest := empty.SampledAt.Add(-10 * time.Minute).Truncate(time.Second)
	eventTime := oldest.Add(time.Minute)
	past, future := empty.SampledAt.Add(-2*time.Minute), empty.SampledAt.Add(time.Hour)
	const leaseToken = "65c4a311-6cf0-4a05-b5a4-2bea997167f2"
	type relayEvent struct {
		occurredAt  time.Time
		availableAt time.Time
		leaseToken  string
		attempts    int
		published   *time.Time
		blocked     *time.Time
	}
	insert := func(tenantID, scopeKind, scopeID string, events ...relayEvent) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO event_relay_streams (tenant_id, scope_kind, scope_id, last_sequence)
			VALUES ($1, $2, $3, $4)`, tenantID, scopeKind, scopeID, len(events))
		must(t, err)
		for i, event := range events {
			id := fmt.Sprintf("event-%s-%s-%s-%d", tenantID, scopeKind, scopeID, i+1)
			_, err := db.ExecContext(ctx, `INSERT INTO event_relay_queue
				(tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version,
				 occurred_at, available_at, lease_token, attempt_count, published_at, blocked_at, blocked_reason)
				VALUES ($1, $2, $3, $4, $5, 'inspection.test', 1, $6, $7, NULLIF($8, '')::uuid, $9, $10, $11,
					CASE WHEN $11::timestamptz IS NOT NULL THEN 'invalid_metadata' END)`, tenantID, scopeKind, scopeID, i+1, id,
				event.occurredAt, event.availableAt, event.leaseToken, event.attempts, event.published, event.blocked)
			must(t, err)
		}
	}
	ready := relayEvent{occurredAt: eventTime, availableAt: past}
	insert("tenant-a", "project", "shared-scope",
		relayEvent{occurredAt: oldest.Add(-time.Hour), availableAt: past, published: &past},
		relayEvent{occurredAt: eventTime, availableAt: future, leaseToken: leaseToken, attempts: 1},
		relayEvent{occurredAt: oldest, availableAt: past},
	)
	insert("tenant-a", "space", "shared-scope", relayEvent{occurredAt: eventTime, availableAt: past, leaseToken: leaseToken, attempts: 2})
	insert("tenant-b", "project", "shared-scope", relayEvent{occurredAt: eventTime, availableAt: future, attempts: 3})
	insert("tenant-a", "project", "ready-scope", ready)
	insert("tenant-b", "space", "shared-scope", relayEvent{occurredAt: eventTime, availableAt: past, attempts: 1, blocked: &past}, ready)
	newerBlock := past.Add(time.Second)
	for i := range 22 {
		insert("tenant-b", "space", fmt.Sprintf("blocked-%02d", i),
			relayEvent{occurredAt: eventTime, availableAt: past, attempts: 1, blocked: &newerBlock})
	}
	for offset, reason := range []string{"invalid_envelope", "invalid_envelope", "invalid_key", "identity_conflict", "outside_history"} {
		must(t, events.QuarantineBrokerEvent(ctx, topic, 0, int64(offset), reason))
	}
	must(t, events.QuarantineBrokerEvent(ctx, "other.events", 0, 0, "invalid_key"))
	_, err = db.ExecContext(ctx, `INSERT INTO event_projection_quarantine (consumer, stream, partition, offset_id, reason)
		VALUES ('other-consumer', $1, 0, 0, 'invalid_key')`, topic)
	must(t, err)

	inspection, err := events.InspectEventPipeline(ctx, topic)
	must(t, err)
	relay := inspection.Relay
	wantHeads := kernelevents.EventRelayHeadCounts{Ready: 2, Leased: 1, RetryWaiting: 1, Blocked: 23}
	if inspection.SampledAt.Location() != time.UTC || relay.PendingEvents != 29 || relay.Heads != wantHeads ||
		relay.OldestPendingOccurredAt == nil || !relay.OldestPendingOccurredAt.Equal(oldest) || relay.OldestPendingOccurredAt.Location() != time.UTC ||
		relay.OldestPendingAgeSeconds == nil || *relay.OldestPendingAgeSeconds != int64(inspection.SampledAt.Sub(oldest)/time.Second) {
		t.Fatalf("unexpected pending and head inspection: %+v", relay)
	}
	if len(relay.BlockedHeads) != 20 {
		t.Fatalf("expected 20 sampled heads out of 23, got %+v", relay.BlockedHeads)
	}
	first := relay.BlockedHeads[0]
	if first.TenantID != "tenant-b" || first.ScopeKind != "space" || first.ScopeID != "shared-scope" || first.Sequence != 1 ||
		first.EventID != "event-tenant-b-space-shared-scope-1" || first.Reason != kernelevents.EventRelayBlockInvalidMetadata ||
		!first.BlockedAt.Equal(past) || first.BlockedAt.Location() != time.UTC || relay.BlockedHeads[19].ScopeID != "blocked-18" {
		t.Fatalf("blocked sample did not use the earliest blocked head and stable tie order: %+v", relay.BlockedHeads)
	}
	wantReasons := kernelevents.EventProjectionQuarantineCounts{InvalidEnvelope: 2, InvalidKey: 1, IdentityConflict: 1, OutsideHistory: 1}
	if inspection.Projection.Consumer != activityConsumer || inspection.Projection.Topic != topic ||
		inspection.Projection.QuarantinedEvents != 5 || inspection.Projection.Reasons != wantReasons {
		t.Fatalf("quarantine counts escaped the topic or consumer scope: %+v", inspection.Projection)
	}
	data, err := json.Marshal(inspection)
	must(t, err)
	for _, secret := range []string{leaseToken, "leaseToken", "inspection.test", "payload"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("inspection exposed private event data: %s", data)
		}
	}
	var leases int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_relay_queue WHERE lease_token IS NOT NULL`).Scan(&leases))
	if leases != 2 {
		t.Fatalf("inspection changed the relay lease state: %d", leases)
	}
}
