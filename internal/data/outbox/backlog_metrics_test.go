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

	empty, err := events.EventBacklogSnapshot(ctx)
	must(t, err)
	if empty != (telemetry.EventBacklogSnapshot{}) {
		t.Fatalf("expected empty event backlog snapshot, got %+v", empty)
	}

	_, err = db.ExecContext(ctx, `INSERT INTO message_offsets
		(consumer, cluster_id, topic_id, group_id, partition, next_offset)
		SELECT 'metrics', 'cluster', gen_random_uuid(), 'group', n, 0 FROM generate_series(0, 2) AS n`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO message_quarantine
		(consumer, cluster_id, topic_id, group_id, partition, offset_id, topic, reason, failures,
		 raw_headers, digest, paused, failed_at)
		SELECT consumer, cluster_id, topic_id, group_id, partition, next_offset, 'events', 'retry',
			CASE WHEN partition = 0 THEN 1 ELSE 5 END, '', decode(repeat('00', 32), 'hex'), partition <> 0,
			now() - CASE partition WHEN 0 THEN interval '1 day' WHEN 1 THEN interval '5 minutes' ELSE interval '1 minute' END
		FROM message_offsets WHERE consumer = 'metrics'`)
	must(t, err)

	messages := []eventbusbiz.Message{
		domainMessage("published"), domainMessage("blocked"), domainMessage("retry"),
		domainMessage("leased"), domainMessage("pending"),
	}
	must(t, commitMessages(ctx, db, messages...))
	_, err = db.ExecContext(ctx, `UPDATE message_relay_queue AS q SET
		created_at = now() - history.age, published_at = history.published,
		blocked_at = history.blocked, blocked_reason = history.reason,
		attempt_count = history.attempts, available_at = history.available, lease_token = history.token
		FROM (VALUES
			($1::uuid, interval '1 day', now(), NULL, NULL, 1, now(), NULL),
			($2::uuid, interval '3 minutes', NULL, now(), 'invalid_metadata', 1, now(), NULL),
			($3::uuid, interval '30 seconds', NULL, NULL, NULL, 1, now() + interval '1 hour', NULL),
			($4::uuid, interval '20 seconds', NULL, NULL, NULL, 1, now() + interval '1 hour', gen_random_uuid()),
			($5::uuid, interval '10 seconds', NULL, NULL, NULL, 0, now(), NULL)
		) AS history(id, age, published, blocked, reason, attempts, available, token)
		WHERE q.event_id = history.id`, messages[0].ID, messages[1].ID, messages[2].ID, messages[3].ID, messages[4].ID)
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
	if !strings.Contains(query, "message_relay_queue ") || !strings.Contains(query, "message_quarantine") ||
		strings.Contains(query, "automation") || strings.Contains(query, "outbox") || strings.Contains(query, "event_log") {
		t.Fatalf("expected only the message queue and paused records, got %s", query)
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
	if !maps.Equal(counts, map[string]int64{"relay": 4, "inbox_quarantine": 2}) ||
		len(ages) != 2 || ages["relay"] < 180 || ages["relay"] >= 86400 {
		t.Fatalf("unexpected event backlog counts=%v ages=%v", counts, ages)
	}
	if age := ages["inbox_quarantine"]; age < 300 || age >= 86400 {
		t.Fatalf("expected age of oldest paused record: %v", ages)
	}
}
