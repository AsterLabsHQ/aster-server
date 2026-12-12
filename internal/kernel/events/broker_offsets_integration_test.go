package events_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	kernelevents "ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/eventbus"
	"ones.local/backend/internal/tools/testworld/pgfixture"
)

func brokerOffsetFixture() (eventbus.BrokerSource, eventbus.Event) {
	return eventbus.BrokerSource{
			ClusterID: "recovery-cluster", TopicID: "d268e0ac-14ae-454e-b65e-8dcd5b934040", Topic: "ones.offsets.v1", GroupID: "ones-offset-fixture",
		}, eventbus.Event{
			EventID: "offset-event-one", TenantID: "offset-tenant", ScopeKind: eventbus.ProjectScope, ScopeID: "offset-project",
			Type: "work_item.created", Sequence: 1, SchemaVersion: 1, OccurredAt: time.Date(2026, 3, 4, 5, 6, 7, 45000, time.UTC),
		}
}

func assertBrokerOffsetCheck(t *testing.T, events *kernelevents.Service, source eventbus.BrokerSource, committed map[int32]int64, want error) {
	t.Helper()
	if err := events.CheckBrokerOffsets(t.Context(), source, committed); !errors.Is(err, want) {
		t.Fatalf("offset check for %s/%s and %v returned %v, want %v", source.TopicID, source.GroupID, committed, err, want)
	}
}

func assertBrokerOffsetProjection(t *testing.T, db *sql.DB, tenantID string, want int) {
	t.Helper()
	var inbox, projected int
	must(t, db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM event_projection_inbox WHERE (consumer,tenant_id)=($1,$2)),
		(SELECT COALESCE(max(event_count),0) FROM event_projection_counts WHERE (consumer,tenant_id)=($1,$2))`,
		activityConsumer, tenantID).Scan(&inbox, &projected))
	if inbox != want || projected != want {
		t.Fatalf("stored inbox/projection = %d/%d, want %d in both", inbox, projected, want)
	}
}

func applyBrokerOffsetFixture(t *testing.T, events *kernelevents.Service, record eventbus.BrokerRecord, wantReason string) {
	t.Helper()
	reason, err := events.ApplyBrokerRecord(t.Context(), record)
	must(t, err)
	if reason != wantReason {
		t.Fatalf("partition %d offset %d reason = %q, want %q", record.Partition, record.Offset, reason, wantReason)
	}
}

func TestBrokerOffsetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := kernelevents.NewService(platformdb.NewTxManager(db))
	source, event := brokerOffsetFixture()
	seedBrokerProjectionHistory(t, db, event)

	assertBrokerOffsetCheck(t, events, source, nil, nil)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: -1}, nil)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 0}, eventbus.ErrBrokerOffsetAhead)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 11}, eventbus.ErrBrokerOffsetAhead)
	assertBrokerOffsetProjection(t, db, event.TenantID, 0)

	// A retained partition can start after zero. Kafka commits the position after the processed record.
	first := eventbus.BrokerRecord{Source: source, Partition: 0, Offset: 10, Event: event}
	applyBrokerOffsetFixture(t, events, first, "")
	assertBrokerOffsetProjection(t, db, event.TenantID, 1)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 11}, nil)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 10}, nil)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 12}, eventbus.ErrBrokerOffsetAhead)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 11, 1: 10}, eventbus.ErrBrokerOffsetAhead)
	applyBrokerOffsetFixture(t, events, first, "")

	// A broker publication can be duplicated at a later position. Progress still advances across a gap.
	later := first
	later.Offset = 14
	applyBrokerOffsetFixture(t, events, later, "")
	assertBrokerOffsetProjection(t, db, event.TenantID, 1)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 15, 1: -1}, nil)

	otherPartition := eventbus.BrokerRecord{Source: source, Partition: 1, Offset: 9, QuarantineReason: "invalid_envelope"}
	applyBrokerOffsetFixture(t, events, otherPartition, "invalid_envelope")
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 15, 1: 10}, nil)

	old := later
	old.Offset++
	old.Event.EventID = "offset-old-branch"
	applyBrokerOffsetFixture(t, events, old, "outside_history")
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 16, 1: 10}, nil)
	replayed := eventbus.BrokerRecord{Source: source, Partition: 0, Offset: old.Offset, QuarantineReason: "invalid_key"}
	applyBrokerOffsetFixture(t, events, replayed, "")
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 17}, eventbus.ErrBrokerOffsetAhead)

	recreatedTopic, otherCluster, otherGroup := source, source, source
	recreatedTopic.TopicID = "42c876d3-1146-4819-9a0b-1e5d34b83afb"
	otherCluster.ClusterID = "replacement-cluster"
	otherGroup.GroupID = "ones-offset-other-group"
	for _, other := range []eventbus.BrokerSource{recreatedTopic, otherCluster, otherGroup} {
		assertBrokerOffsetCheck(t, events, other, map[int32]int64{0: 16}, eventbus.ErrBrokerOffsetAhead)
	}
	replayed.Source = recreatedTopic
	applyBrokerOffsetFixture(t, events, replayed, "invalid_key")
	assertBrokerOffsetCheck(t, events, recreatedTopic, map[int32]int64{0: 16}, nil)
	assertBrokerOffsetCheck(t, events, recreatedTopic, map[int32]int64{0: 16, 1: 10}, eventbus.ErrBrokerOffsetAhead)
	assertBrokerOffsetProjection(t, db, event.TenantID, 1)

	for _, check := range []struct {
		source eventbus.BrokerSource
		reason string
	}{{source, "outside_history"}, {recreatedTopic, "invalid_key"}} {
		var reason string
		must(t, db.QueryRowContext(ctx, `SELECT reason FROM event_projection_quarantine
			WHERE (consumer,stream,cluster_id,topic_id,partition,offset_id)=($1,$2,$3,$4,0,$5)`,
			activityConsumer, check.source.Topic, check.source.ClusterID, check.source.TopicID, old.Offset).Scan(&reason))
		if reason != check.reason {
			t.Fatalf("quarantine for topic ID %s got %q, want %q", check.source.TopicID, reason, check.reason)
		}
	}
}

func TestBrokerOffsetsAtomicRollbackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := kernelevents.NewService(platformdb.NewTxManager(db))
	source, event := brokerOffsetFixture()
	nextEvent := event
	nextEvent.EventID, nextEvent.Sequence = "offset-event-two", 2
	seedBrokerProjectionHistory(t, db, event, nextEvent)
	first := eventbus.BrokerRecord{Source: source, Partition: 0, Offset: 2, Event: event}
	next := first
	next.Offset, next.Event = 3, nextEvent
	quarantine := eventbus.BrokerRecord{Source: source, Partition: 1, Offset: 3, QuarantineReason: "invalid_envelope"}
	applyBrokerOffsetFixture(t, events, first, "")

	assertNoCommit := func(t *testing.T) {
		t.Helper()
		assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 3}, nil)
		assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 4}, eventbus.ErrBrokerOffsetAhead)
		assertBrokerOffsetCheck(t, events, source, map[int32]int64{1: 4}, eventbus.ErrBrokerOffsetAhead)
		assertBrokerOffsetProjection(t, db, event.TenantID, 1)
		inspection, err := events.InspectEventPipeline(ctx, source.Topic)
		must(t, err)
		if inspection.Projection.QuarantinedEvents != 0 {
			t.Fatalf("failed progress write left a quarantine receipt: %+v", inspection.Projection)
		}
	}
	assertBlocked := func(t *testing.T, record eventbus.BrokerRecord, constraint string) {
		t.Helper()
		_, err := events.ApplyBrokerRecord(ctx, record)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != "23514" || postgres.ConstraintName != constraint {
			t.Fatalf("expected partition %d to fail on %s, got %v", record.Partition, constraint, err)
		}
		assertNoCommit(t)
	}
	_, err := db.ExecContext(ctx, `ALTER TABLE event_projection_counts ADD CONSTRAINT fixture_block_projection CHECK (latest_sequence <> 2)`)
	must(t, err)
	assertBlocked(t, next, "fixture_block_projection")
	_, err = db.ExecContext(ctx, `ALTER TABLE event_projection_counts DROP CONSTRAINT fixture_block_projection`)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_projection_partition_offsets ADD CONSTRAINT fixture_block_progress CHECK (next_offset <> 4)`)
	must(t, err)
	for _, record := range []eventbus.BrokerRecord{next, quarantine} {
		assertBlocked(t, record, "fixture_block_progress")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_projection_partition_offsets DROP CONSTRAINT fixture_block_progress`)
	must(t, err)
	applyBrokerOffsetFixture(t, events, next, "")
	applyBrokerOffsetFixture(t, events, quarantine, "invalid_envelope")
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 4, 1: 4}, nil)
	assertBrokerOffsetProjection(t, db, event.TenantID, 2)
	inspection, err := events.InspectEventPipeline(ctx, source.Topic)
	must(t, err)
	if inspection.Projection.QuarantinedEvents != 1 || inspection.Projection.Reasons.InvalidEnvelope != 1 {
		t.Fatalf("successful retry did not persist one quarantine receipt: %+v", inspection.Projection)
	}
}
