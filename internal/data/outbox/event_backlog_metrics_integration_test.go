package outbox_test

import (
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestEventBacklogSnapshotOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := outbox.NewService(platformdb.NewTxManager(db))

	empty, err := events.EventBacklogSnapshot(ctx)
	must(t, err)
	if empty.Outbox.Count != 0 || empty.Outbox.OldestAgeSeconds != 0 ||
		empty.Relay.Count != 0 || empty.Relay.OldestAgeSeconds != 0 {
		t.Fatalf("expected empty event backlog snapshot, got %+v", empty)
	}

	// Insert two unpublished and one published event_relay_queue rows.
	oldest := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	recent := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second)
	publishedAt := recent
	_, err = db.ExecContext(ctx, `INSERT INTO event_relay_streams (tenant_id, scope_kind, scope_id, last_sequence)
		VALUES ('tenant-metrics', 'project', 'proj-metrics', 3)`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO event_relay_queue
		(tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version, occurred_at, published_at)
		VALUES
		('tenant-metrics', 'project', 'proj-metrics', 1, 'evt-pub-1', 'work_item.created', 1, $1, $2),
		('tenant-metrics', 'project', 'proj-metrics', 2, 'evt-pend-2', 'work_item.created', 1, $1, NULL),
		('tenant-metrics', 'project', 'proj-metrics', 3, 'evt-pend-3', 'work_item.updated', 1, $3, NULL)`,
		oldest, publishedAt, recent)
	must(t, err)

	snapshot, err := events.EventBacklogSnapshot(ctx)
	must(t, err)
	if snapshot.Relay.Count != 2 || snapshot.Relay.OldestAgeSeconds < 60 {
		t.Fatalf("unexpected relay backlog snapshot: %+v", snapshot)
	}

	// Verify OTel observable gauge collection via RegisterEventBacklogObserver.
	reader := sdkmetric.NewManualReader()
	cfg := telemetry.DefaultConfig()
	cfg.Enabled = true
	provider, err := telemetry.Init(ctx, cfg, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	must(t, err)
	defer func() { must(t, provider.Shutdown(ctx)) }()

	_, err = provider.RegisterEventBacklogObserver(events.EventBacklogSnapshot)
	must(t, err)

	var rm metricdata.ResourceMetrics
	must(t, reader.Collect(ctx, &rm))
	var sawRelayCount, sawRelayAge bool
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "ones.event.backlog.count":
				for _, dp := range m.Data.(metricdata.Gauge[int64]).DataPoints {
					if q, _ := dp.Attributes.Value(telemetry.AttrQueue); q.AsString() == "relay" && dp.Value == 2 {
						sawRelayCount = true
					}
				}
			case "ones.event.backlog.oldest_age_seconds":
				for _, dp := range m.Data.(metricdata.Gauge[float64]).DataPoints {
					if q, _ := dp.Attributes.Value(telemetry.AttrQueue); q.AsString() == "relay" && dp.Value >= 60 {
						sawRelayAge = true
					}
				}
			}
		}
	}
	if !sawRelayCount || !sawRelayAge {
		t.Fatalf("missing expected OTel backlog metrics from Postgres: count=%t age=%t", sawRelayCount, sawRelayAge)
	}
}
