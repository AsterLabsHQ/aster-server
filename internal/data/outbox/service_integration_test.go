package outbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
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
	db := pgfixture.Open(t, ctx)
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
	entry := outbox.ProjectAuditAndOutboxEntry{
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
	requestCtx, requestSpan := tp.Tracer("test").Start(ctx, "incoming.request")
	err := txManager.ReadWrite(requestCtx, func(tx *sql.Tx) error {
		return outbox.AppendProjectAuditAndOutboxTx(requestCtx, tx, entry)
	})
	requestSpan.End()
	if err != nil {
		t.Fatalf("AppendProjectAuditAndOutboxTx: %v", err)
	}

	// Verify event_outbox.append producer span and attributes.
	spans := exporter.GetSpans()
	var foundOutboxSpan bool
	var enqueueSpan trace.SpanContext
	for _, span := range spans {
		if span.Name == "event_relay.enqueue" {
			enqueueSpan = span.SpanContext
		}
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
	if !enqueueSpan.IsValid() || enqueueSpan.TraceID() != requestSpan.SpanContext().TraceID() {
		t.Fatalf("relay enqueue did not continue the request trace: %+v", enqueueSpan)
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

	var suppressed bool
	if err := db.QueryRowContext(ctx, `SELECT (`+outbox.CustomerOutboxSnapshotSQL+`) IS NULL
		FROM (SELECT event_id, event_type, NULL::jsonb AS customer_payload, payload FROM event_outbox WHERE event_id = $1) o`,
		entry.EventID).Scan(&suppressed); err != nil {
		t.Fatalf("verify customer snapshot requirement: %v", err)
	}
	if !suppressed {
		t.Fatal("a work-item event without a customer snapshot exposed its internal envelope")
	}

	// Verify event_outbox insert failure records error status on the producer span and rolls back audit_events.
	exporter.Reset()
	invalidOutbox := entry
	invalidOutbox.EventID = "evt-eventkit-invalid-outbox"
	invalidOutbox.SchemaVersion = 0
	err = txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return outbox.AppendProjectAuditAndOutboxTx(ctx, tx, invalidOutbox)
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
		return outbox.AppendProjectAuditAndOutboxTx(ctx, tx, failedRelay)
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
	svc := outbox.NewService(txManager)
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
	origin := propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{
		"traceparent": lease.TraceParent, "tracestate": lease.TraceState,
	})
	leasedSpan := trace.SpanContextFromContext(origin)
	if leasedSpan.TraceID() != enqueueSpan.TraceID() || leasedSpan.SpanID() != enqueueSpan.SpanID() {
		t.Fatalf("relay lease lost the transaction trace across commit: %+v", leasedSpan)
	}
	completed, err := svc.CompleteEventRelay(ctx, *lease)
	if err != nil || !completed {
		t.Fatalf("CompleteEventRelay = (%t, %v), want (true, nil)", completed, err)
	}

	source := eventbusbiz.BrokerSource{
		ClusterID: "eventkit-cluster",
		TopicID:   "d268e0ac-14ae-454e-b65e-8dcd5b934040",
		Topic:     "ones.eventkit.v1",
		GroupID:   "ones-eventkit-group",
	}
	reason, err := svc.ApplyBrokerRecord(ctx, eventbusbiz.BrokerRecord{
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
	if err := svc.CheckBrokerOffsets(ctx, source, map[int32]int64{0: 2}); !errors.Is(err, eventbusbiz.ErrBrokerOffsetAhead) {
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
