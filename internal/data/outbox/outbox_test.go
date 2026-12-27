package outbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestEventOriginSQLMatchesExpectedClauses(t *testing.T) {
	for _, clause := range []string{
		"audit.actor_automation_run_id IS NULL",
		"audit.caused_by_automation_run_id IS NULL",
		"audit.actor_cross_space_sync_job_id IS NULL",
	} {
		if !strings.Contains(outbox.EventOriginSQL, clause) {
			t.Fatalf("EventOriginSQL missing %q: %s", clause, outbox.EventOriginSQL)
		}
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

func TestAppendProjectAuditAndOutboxTxOnPostgres(t *testing.T) {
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
	var logSpan trace.SpanContext
	for _, span := range spans {
		if span.Name == "event_log.append" {
			logSpan = span.SpanContext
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
	if !logSpan.IsValid() || logSpan.TraceID() != requestSpan.SpanContext().TraceID() {
		t.Fatalf("log append did not continue the request trace: %+v", logSpan)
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
	if err := db.QueryRowContext(ctx, `SELECT NOT (`+outbox.SnapshotMatchesSQL+`)
		FROM (SELECT tenant_id,project_id,event_id,event_type,schema_version,customer_visible,
            NULL::jsonb AS customer_payload,payload FROM event_outbox WHERE event_id = $1) o`,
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

	failedLog := entry
	failedLog.EventID = "evt-eventkit-invalid-log"
	if _, err := db.ExecContext(ctx, `ALTER TABLE event_log_positions ADD CONSTRAINT test_reject_log
		CHECK (event_id <> 'evt-eventkit-invalid-log')`); err != nil {
		t.Fatalf("add log test constraint: %v", err)
	}
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return outbox.AppendProjectAuditAndOutboxTx(ctx, tx, failedLog)
	}); err == nil {
		t.Fatal("expected log insert to fail")
	}
	var logRolledBack bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM audit_events WHERE id = $1)
		AND NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = $1)
		AND (SELECT last_sequence = 1 FROM event_log_streams
			WHERE (tenant_id, scope_kind, scope_id) = ($2, 'project', $3))`, failedLog.EventID, tenantID, projectID).Scan(&logRolledBack); err != nil {
		t.Fatalf("verify log rollback: %v", err)
	}
	if !logRolledBack {
		t.Fatal("failed log insert changed the audit, outbox, or stream sequence")
	}

	// Local history is never pending broker work.
	backlog, err := outbox.NewService(txManager).EventBacklogSnapshot(ctx)
	must(t, err)
	if backlog.Relay.Count != 0 || backlog.Relay.OldestAgeSeconds != 0 {
		t.Fatalf("a log entry reached the message queue: %+v", backlog.Relay)
	}
}

func TestEventLogAllocatesByCommitOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	const earlier, later = "outbox-first-commit-second", "outbox-second-commit-first"

	first, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer first.Rollback()
	appendLogTestEvent(t, ctx, first.Tx, schema.DemoProjectID, earlier)
	var positioned bool
	must(t, first.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_log_positions WHERE event_id = $1)`, earlier).Scan(&positioned))
	if positioned {
		t.Fatal("log position was assigned in the transaction before its tail")
	}

	second, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer second.Rollback()
	appendLogTestEvent(t, ctx, second.Tx, schema.DemoProjectID, later)
	must(t, second.Commit())
	var reversed bool
	must(t, first.QueryRowContext(ctx, `SELECT a.position < b.position
		FROM event_outbox a CROSS JOIN event_outbox b WHERE (a.event_id, b.event_id) = ($1, $2)`,
		earlier, later).Scan(&reversed))
	if !reversed {
		t.Fatal("the first transaction did not get the smaller outbox position")
	}
	assertPosition := func(eventID string, sequence int64) {
		t.Helper()
		var matches bool
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM event_log_positions p JOIN event_outbox o
			    ON (p.tenant_id, p.scope_id, p.outbox_position, p.event_id) = (o.tenant_id, o.project_id, o.position, o.event_id)
			WHERE p.scope_kind = 'project' AND p.event_id = $1 AND p.stream_sequence = $2)`, eventID, sequence).Scan(&matches))
		if !matches {
			t.Fatalf("expected %s at sequence %d with the matching outbox row", eventID, sequence)
		}
	}
	assertPosition(later, 1)
	must(t, first.Commit())
	assertPosition(earlier, 2)
	assertPosition(later, 1)
}

func TestEventLogLocksStreamsInScopeOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	const tenant, low, high = schema.DemoTenantID, schema.DemoProjectID, "log-higher-project"
	_, err := db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, space_id, name)
		SELECT tenant_id, $3, space_id, 'Higher stream' FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenant, low, high)
	must(t, err)
	manager := platformdb.NewTxManager(db)
	must(t, manager.ReadWrite(ctx, func(tx *sql.Tx) error {
		for _, projectID := range []string{low, high} {
			sequence, err := outbox.LockProjectStream(ctx, tx, tenant, projectID)
			if err != nil {
				return err
			}
			if sequence != 0 {
				t.Fatalf("new stream %q starts at %d, want 0", projectID, sequence)
			}
		}
		return nil
	}))

	barrier, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer barrier.Rollback()
	var blocker int
	must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM event_log_streams
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) FOR UPDATE`, tenant, low).Scan(&blocker))

	descending, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer descending.Rollback()
	appendLogTestEvent(t, ctx, descending.Tx, high, "log-high-first")
	appendLogTestEvent(t, ctx, descending.Tx, low, "log-low-second")
	ascending, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer ascending.Rollback()
	appendLogTestEvent(t, ctx, ascending.Tx, low, "log-low-first")
	appendLogTestEvent(t, ctx, ascending.Tx, high, "log-high-second")

	descended := make(chan error, 1)
	go func() { descended <- descending.Commit() }()
	pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "INSERT INTO event_log_streams", descended)
	probe, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer probe.Rollback()
	var unallocated int64
	must(t, probe.QueryRowContext(ctx, `SELECT last_sequence FROM event_log_streams
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) FOR UPDATE NOWAIT`,
		tenant, high).Scan(&unallocated))
	if unallocated != 0 {
		t.Fatalf("higher scope was allocated before lower scope, head=%d", unallocated)
	}
	must(t, probe.Rollback())
	ascended := make(chan error, 1)
	go func() { ascended <- ascending.Commit() }()
	must(t, barrier.Commit())
	for _, done := range []<-chan error{descended, ascended} {
		select {
		case err := <-done:
			must(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	var streams, events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(last_sequence), 0)
		FROM event_log_streams WHERE tenant_id = $1 AND scope_kind = 'project'
		AND scope_id = ANY($2::text[]) AND last_sequence = 2`, tenant, []string{low, high}).Scan(&streams, &events))
	if streams != 2 || events != 4 {
		t.Fatalf("expected two contiguous events per stream, got %d streams and %d events", streams, events)
	}
}

func appendLogTestEvent(t *testing.T, ctx context.Context, tx *sql.Tx, projectID, eventID string) {
	t.Helper()
	must(t, outbox.AppendProjectAuditAndOutboxTx(ctx, tx, outbox.ProjectAuditAndOutboxEntry{
		TenantID: schema.DemoTenantID, ProjectID: projectID, EventID: eventID,
		ActorMemberID: schema.DemoMemberID, RequestID: eventID, EventType: "work_item.updated",
		SchemaVersion: 1, ResourceType: "work_item", ResourceID: "log-test",
		Details: []byte(`{}`), Payload: []byte(`{}`), OccurredAt: time.Now().UTC(),
	}))
}

func TestEventLogScopesAndRollbacksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	transactions := platformdb.NewTxManager(db)
	const tenantID = schema.DemoTenantID
	const firstProject = schema.DemoProjectID
	const secondProject = "log-second-project"
	var spaceID string
	must(t, db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, firstProject).Scan(&spaceID))
	_, err := db.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, space_id, name) VALUES ($1, $2, $3, 'Second stream')`,
		tenantID, secondProject, spaceID)
	must(t, err)
	when := time.Date(2026, 3, 1, 8, 0, 0, 123456000, time.UTC)
	projectEvent := func(tx *sql.Tx, projectID, eventID string) error {
		return outbox.AppendProjectAuditAndOutboxTx(ctx, tx, outbox.ProjectAuditAndOutboxEntry{
			EventID: eventID, TenantID: tenantID, ProjectID: projectID, ActorMemberID: schema.DemoMemberID,
			RequestID: "log-test", EventType: "work_item.updated", SchemaVersion: 2,
			ResourceType: "work_item", ResourceID: "private-resource", OccurredAt: when,
			Details: []byte(`{"secret":"audit"}`), Payload: []byte(`{"secret":"payload"}`),
		})
	}
	commitProjectEvent := func(projectID, eventID string) {
		t.Helper()
		must(t, transactions.ReadWrite(ctx, func(tx *sql.Tx) error {
			return projectEvent(tx, projectID, eventID)
		}))
	}
	spaceEvent := func(tx *sql.Tx, eventID string) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_audit_events
			(id, tenant_id, space_id, actor_member_id, request_id, event_type, details, occurred_at)
			VALUES ($1, $2, $3, $4, 'log-test', 'space.config_copied', '{"secret":"audit"}', $5)`,
			eventID, tenantID, spaceID, schema.DemoMemberID, when); err != nil {
			return err
		}
		return outbox.AppendSpaceEventOutbox(ctx, tx, outbox.SpaceOutboxEntry{
			EventID: eventID, TenantID: tenantID, SpaceID: spaceID, EventType: "space.config_copied",
			SchemaVersion: 2, Payload: []byte(`{"secret":"payload"}`), OccurredAt: when,
		})
	}
	check := func(kind, scope, eventID, eventType string, sequence int64) {
		t.Helper()
		var matches bool
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM event_log_positions p
			WHERE (p.tenant_id, p.scope_kind, p.scope_id, p.event_id, p.event_type, p.stream_sequence, p.occurred_at) =
				($1, $2, $3, $4, $5, $6, $7)
			AND p.outbox_position = CASE p.scope_kind
				WHEN 'project' THEN (SELECT position FROM event_outbox WHERE event_id = p.event_id AND schema_version = 2)
				WHEN 'space' THEN (SELECT position FROM space_event_outbox WHERE event_id = p.event_id AND schema_version = 2)
			END)`, tenantID, kind, scope, eventID, eventType, sequence, when).Scan(&matches))
		if !matches {
			t.Fatalf("missing %s log entry for %s at sequence %d", kind, eventID, sequence)
		}
	}
	first, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer first.Rollback()
	must(t, projectEvent(first.Tx, firstProject, "log-first-1"))
	must(t, projectEvent(first.Tx, firstProject, "log-first-2"))
	commitProjectEvent(secondProject, "log-second-1")
	check("project", secondProject, "log-second-1", "work_item.updated", 1)
	must(t, first.Commit())
	check("project", firstProject, "log-first-1", "work_item.updated", 1)
	check("project", firstProject, "log-first-2", "work_item.updated", 2)

	// A space can reuse a project's event ID while advancing its own stream.
	must(t, transactions.ReadWrite(ctx, func(tx *sql.Tx) error {
		return spaceEvent(tx, "log-first-1")
	}))
	check("space", spaceID, "log-first-1", "space.config_copied", 1)

	rolledBack, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer rolledBack.Rollback()
	must(t, projectEvent(rolledBack.Tx, firstProject, "log-rolled-back"))
	must(t, rolledBack.Rollback())
	var rollbackClean bool
	must(t, db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM event_log_positions WHERE event_id = 'log-rolled-back')
		AND NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = 'log-rolled-back')
		AND NOT EXISTS (SELECT 1 FROM audit_events WHERE id = 'log-rolled-back')`).Scan(&rollbackClean))
	if !rollbackClean {
		t.Fatal("source transaction rollback leaked an event")
	}
	commitProjectEvent(firstProject, "log-first-3")
	check("project", firstProject, "log-first-3", "work_item.updated", 3)

	saved, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer saved.Rollback()
	_, err = saved.ExecContext(ctx, `SAVEPOINT discarded_events`)
	must(t, err)
	must(t, projectEvent(saved.Tx, firstProject, "log-project-discarded"))
	must(t, spaceEvent(saved.Tx, "log-space-discarded"))
	_, err = saved.ExecContext(ctx, `ROLLBACK TO SAVEPOINT discarded_events`)
	must(t, err)
	must(t, spaceEvent(saved.Tx, "log-space-retained"))
	must(t, saved.Commit())
	check("space", spaceID, "log-space-retained", "space.config_copied", 2)
	must(t, db.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM event_log_positions WHERE event_id IN ('log-project-discarded', 'log-space-discarded'))
		AND NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = 'log-project-discarded')
		AND NOT EXISTS (SELECT 1 FROM space_event_outbox WHERE event_id = 'log-space-discarded')
		AND NOT EXISTS (SELECT 1 FROM audit_events WHERE id = 'log-project-discarded')
		AND NOT EXISTS (SELECT 1 FROM space_audit_events WHERE id = 'log-space-discarded')`).Scan(&rollbackClean))
	if !rollbackClean {
		t.Fatal("savepoint rollback leaked an audit, outbox, or log entry")
	}
	commitProjectEvent(firstProject, "log-first-4")
	check("project", firstProject, "log-first-4", "work_item.updated", 4)
}
