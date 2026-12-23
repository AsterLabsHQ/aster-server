package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// AuditEntry identifies the actor and optional origin of a standalone service event.
type AuditEntry struct {
	EventID                     string
	TenantID                    string
	ScopeKind                   string
	ScopeID                     string
	ActorKind                   string
	ActorID                     string
	OriginKind                  string
	OriginID                    string
	CausedByAutomationProjectID string
	CausedByAutomationRunID     string
	RequestID                   string
	EventType                   string
	ResourceType                string
	ResourceID                  string
	ResourceRevision            int64
	Details                     json.RawMessage
	PrivateChanges              json.RawMessage
	OccurredAt                  time.Time
}

// AppendAuditTx records the audit alongside the business write and its receipt.
func AppendAuditTx(ctx context.Context, tx *sql.Tx, entry AuditEntry) error {
	// Validate the same UTC instant and precision that the relay will read.
	at := entry.OccurredAt.UTC().Truncate(time.Microsecond)
	if at.IsZero() || at.Year() < 1 || at.Year() > 9999 {
		return errors.New("event occurrence time is invalid")
	}
	var privateChanges any
	if len(entry.PrivateChanges) > 0 {
		privateChanges = string(entry.PrivateChanges)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_events (id, tenant_id, scope_kind, scope_id,
		actor_kind, actor_id, origin_kind, origin_id, caused_by_automation_project_id, caused_by_automation_run_id,
		request_id, event_type, resource_type, resource_id, resource_revision, details, private_changes, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NULLIF($15::bigint, 0), $16, $17, $18)`,
		entry.EventID, entry.TenantID, entry.ScopeKind, entry.ScopeID,
		entry.ActorKind, nullableActorID(entry.ActorID), nullableActorID(entry.OriginKind), nullableActorID(entry.OriginID),
		nullableActorID(entry.CausedByAutomationProjectID), nullableActorID(entry.CausedByAutomationRunID),
		entry.RequestID, entry.EventType, entry.ResourceType, entry.ResourceID, entry.ResourceRevision,
		string(entry.Details), privateChanges, at)
	return err
}

// GenericEventOriginSQL excludes direct and derived automation and cross-space
// events. A system action with no such origin remains eligible.
const GenericEventOriginSQL = `audit.actor_kind NOT IN ` + derivedKindsSQL + `
	AND COALESCE(audit.origin_kind, '') NOT IN ` + derivedKindsSQL + `
	AND audit.caused_by_automation_run_id IS NULL`

const derivedKindsSQL = `('automation', 'automation_run', 'cross_space', 'cross_space_sync', 'cross_space_sync_job')`

// OutboxEntry is the transitional v1 envelope for standalone databases.
type OutboxEntry struct {
	EventID       string
	TenantID      string
	ScopeKind     string
	ScopeID       string
	EventType     string
	SchemaVersion int
	Payload       json.RawMessage
}

// AppendOutboxTx pairs a v1 event with its audit in the caller's managed
// transaction. A missing, mismatched or invalidly dated audit returns sql.ErrNoRows.
func AppendOutboxTx(ctx context.Context, tx *sql.Tx, entry OutboxEntry) error {
	event := eventbusbiz.Event{
		EventID: entry.EventID, TenantID: entry.TenantID, ScopeKind: entry.ScopeKind, ScopeID: entry.ScopeID,
		Type: entry.EventType, SchemaVersion: entry.SchemaVersion,
	}
	if err := event.ValidateMetadata(); err != nil {
		return err
	}
	ctx, span := otel.GetTracerProvider().Tracer(outboxInstrumentationScope).Start(ctx, "event_outbox.append",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("ones.event.type", entry.EventType),
			attribute.String("messaging.message.id", entry.EventID)))
	defer span.End()
	var position int64
	err := tx.QueryRowContext(ctx, `INSERT INTO event_outbox
		(event_id, tenant_id, scope_kind, scope_id, event_type, schema_version, payload, occurred_at)
		SELECT id, tenant_id, scope_kind, scope_id, event_type, $6, $7, occurred_at
		FROM audit_events
		WHERE (id, tenant_id, scope_kind, scope_id, event_type) = ($1, $2, $3, $4, $5)
			AND occurred_at > TIMESTAMPTZ '0001-01-01 00:00:00+00'
			AND occurred_at < TIMESTAMPTZ '10000-01-01 00:00:00+00'
		RETURNING position`, entry.EventID, entry.TenantID, entry.ScopeKind, entry.ScopeID,
		entry.EventType, entry.SchemaVersion, string(entry.Payload)).Scan(&position)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "event_outbox_insert_failed")
		return err
	}
	if err := standaloneRelayBatch.Add(tx, position); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "event_relay_stage_failed")
		return err
	}
	return nil
}

var standaloneRelayBatch = platformdb.NewCommitBatch(flushStandaloneRelayBatch)

func flushStandaloneRelayBatch(ctx context.Context, tx *sql.Tx, positions []int64) error {
	ctx, span := otel.GetTracerProvider().Tracer(outboxInstrumentationScope).Start(ctx, "event_relay.enqueue")
	defer span.End()
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	_, err := tx.ExecContext(ctx, `WITH outgoing AS MATERIALIZED (
		SELECT tenant_id, scope_kind, scope_id, position, event_id, event_type, schema_version, occurred_at
		FROM event_outbox WHERE position = ANY($3::bigint[])
	)`+enqueueRelaySQL, carrier.Get("traceparent"), carrier.Get("tracestate"), positions)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "event_relay_enqueue_failed")
	}
	return err
}
