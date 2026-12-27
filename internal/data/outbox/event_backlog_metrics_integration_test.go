package outbox_test

import (
	"maps"
	"strings"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestEventBacklogSnapshotOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	events := outbox.NewService(platformdb.NewTxManager(db))

	// A shared v1 database can already have quarantine history at upgrade.
	_, err := db.ExecContext(ctx, `INSERT INTO event_projection_quarantine
		(consumer, stream, partition, offset_id, reason)
		VALUES ('scope-activity-v1', 'events', 0, 1, 'invalid_key')`)
	must(t, err)
	empty, err := events.EventBacklogSnapshot(ctx)
	must(t, err)
	if empty != (telemetry.EventBacklogSnapshot{}) {
		t.Fatalf("expected empty event backlog snapshot, got %+v", empty)
	}

	_, err = db.ExecContext(ctx, `INSERT INTO event_projection_partition_offsets
		(consumer, cluster_id, topic_id, group_id, partition, next_offset)
		SELECT 'metrics-v2', 'cluster', gen_random_uuid(), 'group', n, 0 FROM generate_series(0, 2) AS n`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO event_projection_quarantine_v2
		(consumer, cluster_id, topic_id, group_id, partition, offset_id, topic, reason, failures,
		 raw_headers, digest, paused, failed_at)
		SELECT consumer, cluster_id, topic_id, group_id, partition, next_offset, 'events', 'retry',
			CASE WHEN partition = 0 THEN 1 ELSE 5 END, '', decode(repeat('00', 32), 'hex'), partition <> 0,
			now() - CASE partition WHEN 0 THEN interval '1 day' WHEN 1 THEN interval '5 minutes' ELSE interval '1 minute' END
		FROM event_projection_partition_offsets WHERE consumer = 'metrics-v2'`)
	must(t, err)

	_, err = db.ExecContext(ctx, `INSERT INTO event_relay_streams (tenant_id, scope_kind, scope_id, last_sequence)
		VALUES ('tenant-metrics', 'project', 'proj-metrics', 5)`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO event_relay_queue
		(tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version, occurred_at,
		published_at, blocked_at, blocked_reason, attempt_count, available_at, lease_token)
		SELECT 'tenant-metrics', 'project', 'proj-metrics', seq, id, 'work_item.created', 1,
			now() - age, published, blocked, reason, attempts, available, token
		FROM (VALUES
			(1, 'published', interval '1 day', now(), NULL, NULL, 1, now(), NULL),
			(2, 'blocked', interval '2 minutes', NULL, now(), 'invalid_metadata', 1, now(), NULL),
			(3, 'retry', interval '30 seconds', NULL, NULL, NULL, 1, now() + interval '1 hour', NULL),
			(4, 'leased', interval '20 seconds', NULL, NULL, NULL, 1, now() + interval '1 hour', gen_random_uuid()),
			(5, 'pending', interval '10 seconds', NULL, NULL, NULL, 0, now(), NULL)
		) AS q(seq, id, age, published, blocked, reason, attempts, available, token)`)
	must(t, err)
	messages := []eventbusbiz.Message{domainMessage("published"), domainMessage("blocked"), domainMessage("pending")}
	must(t, commitMessages(ctx, db, messages...))
	_, err = db.ExecContext(ctx, `UPDATE event_relay_queue_v2 SET
		created_at = now() - CASE event_id WHEN $1::uuid THEN interval '1 day' WHEN $2::uuid THEN interval '3 minutes' ELSE interval '0' END,
		published_at = CASE event_id WHEN $1::uuid THEN now() END,
		blocked_at = CASE event_id WHEN $2::uuid THEN now() END,
		blocked_reason = CASE event_id WHEN $2::uuid THEN 'invalid_key' END`, messages[0].ID, messages[1].ID)
	must(t, err)

	reader := sdkmetric.NewManualReader()
	cfg := telemetry.DefaultConfig()
	cfg.Enabled = true
	provider, err := telemetry.Init(ctx, cfg, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	must(t, err)
	defer func() { must(t, provider.Shutdown(ctx)) }()
	_, err = provider.RegisterEventBacklogObserver(events.EventBacklogSnapshot)
	must(t, err)

	var rm metricdata.ResourceMetrics
	statements, err := trace.Capture(func() error { return reader.Collect(ctx, &rm) })
	must(t, err)
	if len(statements) != 1 {
		t.Fatalf("want one event backlog query, got %d", len(statements))
	}
	query := strings.ToLower(statements[0].SQL)
	if !strings.Contains(query, "event_relay_queue ") || !strings.Contains(query, "event_relay_queue_v2 ") ||
		!strings.Contains(query, "event_projection_quarantine_v2") ||
		strings.Contains(query, "automation") || strings.Contains(query, "event_outbox") {
		t.Fatalf("expected a query of both relay queues and the paused records, got %s", query)
	}

	counts := map[string]int64{}
	ages := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "ones.event.backlog.count":
				for _, dp := range m.Data.(metricdata.Gauge[int64]).DataPoints {
					q, _ := dp.Attributes.Value(telemetry.AttrQueue)
					counts[q.AsString()] = dp.Value
				}
			case "ones.event.backlog.oldest_age_seconds":
				for _, dp := range m.Data.(metricdata.Gauge[float64]).DataPoints {
					q, _ := dp.Attributes.Value(telemetry.AttrQueue)
					ages[q.AsString()] = dp.Value
				}
			}
		}
	}
	if !maps.Equal(counts, map[string]int64{"relay": 6, "inbox_quarantine": 2}) ||
		len(ages) != 2 || ages["relay"] < 180 || ages["relay"] >= 86400 {
		t.Fatalf("unexpected event backlog counts=%v ages=%v", counts, ages)
	}
	if age := ages["inbox_quarantine"]; age < 300 || age >= 86400 {
		t.Fatalf("expected age of oldest paused v2 record: %v", ages)
	}
}
