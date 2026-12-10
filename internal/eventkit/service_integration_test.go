package eventkit_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"ones.local/backend/internal/eventbus"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
)

func openEventkitTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable eventkit PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse ONES_TEST_DATABASE_URL: %v", err)
	}
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS extensions; CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA extensions`); err != nil {
		t.Fatalf("ensure pg_trgm extension: %v", err)
	}
	schema := pgx.Identifier{"ones_eventkit_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create temp schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop temp schema: %v", err)
		}
	})
	scoped := cfg.Copy()
	if scoped.RuntimeParams == nil {
		scoped.RuntimeParams = make(map[string]string)
	}
	scoped.RuntimeParams["search_path"] = schema + ",extensions,public"
	conn := stdlib.OpenDB(*scoped)
	t.Cleanup(func() { _ = conn.Close() })

	rawSQL, err := os.ReadFile(filepath.Join("..", "store", "migrations", "0001_baseline.sql"))
	if err != nil {
		t.Fatalf("read baseline SQL: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	if _, err := conn.ExecContext(ctx, string(rawSQL)); err != nil {
		t.Fatalf("apply baseline schema: %v", err)
	}
	return conn
}

func seedEventkitProject(t *testing.T, ctx context.Context, db *sql.DB, tenantID, spaceID, projectID, memberID string) {
	t.Helper()
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Eventkit Tenant')`, []any{tenantID, tenantID}},
		{`INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ($1, $2, 'agent', 'Eventkit Member')`, []any{tenantID, memberID}},
		{`INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Eventkit Space')`, []any{tenantID, spaceID}},
		{`INSERT INTO projects (tenant_id, id, space_id, name) VALUES ($1, $2, $3, 'Eventkit Project')`, []any{tenantID, projectID, spaceID}},
	} {
		if _, err := db.ExecContext(ctx, step.query, step.args...); err != nil {
			t.Fatalf("seed %q: %v", step.query, err)
		}
	}
}

func TestAppendProjectAuditAndOutboxTxAndPipelineLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openEventkitTestDB(t, ctx)
	const (
		tenantID  = "tenant-eventkit"
		spaceID   = "space-eventkit"
		projectID = "project-eventkit"
		memberID  = "member-eventkit"
	)
	seedEventkitProject(t, ctx, db, tenantID, spaceID, projectID, memberID)

	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = tp.Shutdown(context.Background())
	})

	occurredAt := time.Date(2026, 3, 5, 10, 0, 0, 123000, time.UTC)
	entry := eventkit.ProjectAuditAndOutboxEntry{
		EventID:          "evt-eventkit-1",
		TenantID:         tenantID,
		ProjectID:        projectID,
		ActorMemberID:    memberID,
		RequestID:        "req-eventkit-1",
		EventType:        "work_item.created",
		SchemaVersion:    1,
		ResourceType:     "work_item",
		ResourceID:       "rec-eventkit-1",
		ResourceRevision: 1,
		Details:          json.RawMessage(`{"title":"Created"}`),
		PrivateChanges:   json.RawMessage(`[{"field":"title","after":"Created"}]`),
		Payload:          json.RawMessage(`{"event_id":"evt-eventkit-1","type":"work_item.created"}`),
		CustomerPayload:  json.RawMessage(`{"event_id":"evt-eventkit-1","type":"work_item.created"}`),
		OccurredAt:       occurredAt,
	}

	txManager := platformdb.NewTxManager(db)
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return eventkit.AppendProjectAuditAndOutboxTx(ctx, tx, entry)
	}); err != nil {
		t.Fatalf("AppendProjectAuditAndOutboxTx: %v", err)
	}

	// Verify event_outbox.append producer span and attributes.
	spans := exporter.GetSpans()
	var foundOutboxSpan bool
	for _, span := range spans {
		if span.Name != "event_outbox.append" {
			continue
		}
		foundOutboxSpan = true
		if span.SpanKind != trace.SpanKindProducer {
			t.Fatalf("event_outbox.append SpanKind = %v, want Producer", span.SpanKind)
		}
		attrs := make(map[attribute.Key]string, len(span.Attributes))
		for _, attr := range span.Attributes {
			attrs[attr.Key] = attr.Value.AsString()
		}
		if attrs["ones.event.type"] != "work_item.created" ||
			attrs["ones.resource.type"] != "work_item" ||
			attrs["messaging.message.id"] != "evt-eventkit-1" {
			t.Fatalf("unexpected event_outbox.append attributes: %+v", attrs)
		}
		if span.Status.Code == codes.Error {
			t.Fatalf("unexpected error status on successful outbox append: %+v", span.Status)
		}
	}
	if !foundOutboxSpan {
		t.Fatalf("expected event_outbox.append producer span, got %d spans", len(spans))
	}

	// Verify audit_events + event_outbox persistence.
	var customerVisible bool
	var privateChanges string
	if err := db.QueryRowContext(ctx, `SELECT a.private_changes::text, o.customer_visible
		FROM audit_events a JOIN event_outbox o ON o.event_id = a.id
		WHERE a.id = $1`, entry.EventID).Scan(&privateChanges, &customerVisible); err != nil {
		t.Fatalf("verify audit/outbox row: %v", err)
	}
	if !customerVisible || !strings.Contains(privateChanges, `"field"`) {
		t.Fatalf("unexpected audit/outbox persistence: customerVisible=%t privateChanges=%s", customerVisible, privateChanges)
	}

	// Verify event_outbox insert failure records error status on the producer span and rolls back audit_events.
	exporter.Reset()
	invalidOutbox := entry
	invalidOutbox.EventID = "evt-eventkit-invalid-outbox"
	invalidOutbox.SchemaVersion = 0
	err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return eventkit.AppendProjectAuditAndOutboxTx(ctx, tx, invalidOutbox)
	})
	if err == nil {
		t.Fatal("expected invalid schema_version outbox insert to fail")
	}
	var sawErrorSpan bool
	for _, span := range exporter.GetSpans() {
		if span.Name == "event_outbox.append" &&
			span.Status.Code == codes.Error &&
			span.Status.Description == "event_outbox_insert_failed" {
			sawErrorSpan = true
		}
	}
	if !sawErrorSpan {
		t.Fatalf("expected error event_outbox.append span on outbox failure, got %+v", exporter.GetSpans())
	}
	var leakedAudit int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE id = $1`, invalidOutbox.EventID).Scan(&leakedAudit); err != nil {
		t.Fatalf("check audit rollback: %v", err)
	}
	if leakedAudit != 0 {
		t.Fatalf("failed outbox insert leaked %d audit_events rows", leakedAudit)
	}

	failedRelay := entry
	failedRelay.EventID = "evt-eventkit-invalid-relay"
	if _, err := db.ExecContext(ctx, `ALTER TABLE event_relay_queue ADD CONSTRAINT test_reject_relay
		CHECK (event_id <> 'evt-eventkit-invalid-relay')`); err != nil {
		t.Fatalf("add relay test constraint: %v", err)
	}
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return eventkit.AppendProjectAuditAndOutboxTx(ctx, tx, failedRelay)
	}); err == nil {
		t.Fatal("expected relay insert to fail")
	}
	var relayRolledBack bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM audit_events WHERE id = $1)
		AND NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = $1)
		AND (SELECT last_sequence = 1 FROM event_relay_streams
			WHERE (tenant_id, scope_kind, scope_id) = ($2, 'project', $3))`, failedRelay.EventID, tenantID, projectID).Scan(&relayRolledBack); err != nil {
		t.Fatalf("verify relay rollback: %v", err)
	}
	if !relayRolledBack {
		t.Fatal("failed relay insert changed the audit, outbox, or stream sequence")
	}

	// Exercise Service end-to-end: relay -> broker projection/offsets -> rebuild -> inspect -> backlog.
	svc := eventkit.NewService(txManager)
	backlogBefore, err := svc.EventBacklogSnapshot(ctx)
	if err != nil {
		t.Fatalf("EventBacklogSnapshot before relay: %v", err)
	}
	if backlogBefore.Relay.Count != 1 {
		t.Fatalf("expected 1 pending relay event, got %+v", backlogBefore)
	}

	lease, err := svc.LeaseEventRelay(ctx)
	if err != nil {
		t.Fatalf("LeaseEventRelay: %v", err)
	}
	if lease == nil || lease.Event.EventID != entry.EventID || lease.Event.Sequence != 1 {
		t.Fatalf("unexpected relay lease: %+v", lease)
	}
	completed, err := svc.CompleteEventRelay(ctx, *lease)
	if err != nil || !completed {
		t.Fatalf("CompleteEventRelay = (%t, %v), want (true, nil)", completed, err)
	}

	source := eventbus.BrokerSource{
		ClusterID: "eventkit-cluster",
		TopicID:   "d268e0ac-14ae-454e-b65e-8dcd5b934040",
		Topic:     "ones.eventkit.v1",
		GroupID:   "ones-eventkit-group",
	}
	reason, err := svc.ApplyBrokerRecord(ctx, eventbus.BrokerRecord{
		Source:    source,
		Partition: 0,
		Offset:    0,
		Event:     lease.Event,
	})
	if err != nil || reason != "" {
		t.Fatalf("ApplyBrokerRecord = (%q, %v), want (\"\", nil)", reason, err)
	}
	if err := svc.CheckBrokerOffsets(ctx, source, map[int32]int64{0: 1}); err != nil {
		t.Fatalf("CheckBrokerOffsets at durable offset: %v", err)
	}
	if err := svc.CheckBrokerOffsets(ctx, source, map[int32]int64{0: 2}); !errors.Is(err, eventbus.ErrBrokerOffsetAhead) {
		t.Fatalf("CheckBrokerOffsets ahead = %v, want ErrBrokerOffsetAhead", err)
	}

	rebuilt, err := svc.RebuildBrokerProjection(ctx)
	if err != nil {
		t.Fatalf("RebuildBrokerProjection: %v", err)
	}
	if rebuilt.InboxEvents != 1 || rebuilt.CountRows != 1 {
		t.Fatalf("unexpected rebuild result: %+v", rebuilt)
	}

	inspection, err := svc.InspectEventPipeline(ctx, source.Topic)
	if err != nil {
		t.Fatalf("InspectEventPipeline: %v", err)
	}
	if inspection.Relay.PendingEvents != 0 || inspection.Projection.QuarantinedEvents != 0 || inspection.Projection.Topic != source.Topic {
		t.Fatalf("unexpected inspection snapshot: %+v", inspection)
	}

	backlogAfter, err := svc.EventBacklogSnapshot(ctx)
	if err != nil {
		t.Fatalf("EventBacklogSnapshot after relay: %v", err)
	}
	if backlogAfter.Relay.Count != 0 {
		t.Fatalf("expected 0 pending relay events after completion, got %+v", backlogAfter)
	}
}
