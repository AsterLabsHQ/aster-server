package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const outboxInstrumentationScope = "github.com/AsterLabsHQ/aster-server/internal/data/outbox"

// ProjectAuditAndOutboxEntry describes a project-scoped audit record and its
// paired transactional event outbox row.
type ProjectAuditAndOutboxEntry struct {
	EventID                     string
	TenantID                    string
	ProjectID                   string
	ActorMemberID               string
	ActorApplicationID          string
	ActorInstallationID         string
	ActorAutomationRunID        string
	ActorCrossSpaceSyncJobID    string
	ActorWorkItemTypeReuseID    string
	CausedByAutomationProjectID string
	CausedByAutomationRunID     string
	RequestID                   string
	EventType                   string
	SchemaVersion               int
	ResourceType                string
	ResourceID                  string
	ResourceRevision            int64
	Details                     json.RawMessage
	PrivateChanges              json.RawMessage
	Payload                     json.RawMessage
	CustomerPayload             json.RawMessage
	OccurredAt                  time.Time
}

// AppendProjectAuditAndOutboxTx records the project audit and outbox entry.
// The relay entry is written by the caller's managed transaction at commit.
func AppendProjectAuditAndOutboxTx(ctx context.Context, tx *sql.Tx, entry ProjectAuditAndOutboxEntry) error {
	var privateChanges, customerPayload any
	if len(entry.PrivateChanges) > 0 {
		privateChanges = string(entry.PrivateChanges)
	}
	if entry.CustomerPayload != nil {
		customerPayload = string(entry.CustomerPayload)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id,
		actor_application_id, actor_installation_id, actor_automation_run_id, actor_cross_space_sync_job_id,
		caused_by_automation_project_id, caused_by_automation_run_id, request_id, event_type, resource_type,
		resource_id, resource_revision, details, occurred_at, private_changes, actor_work_item_type_reuse_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NULLIF($15::bigint, 0), $16, $17, $18, $19)`,
		entry.EventID, entry.TenantID, entry.ProjectID,
		nullableActorID(entry.ActorMemberID), nullableActorID(entry.ActorApplicationID),
		nullableActorID(entry.ActorInstallationID), nullableActorID(entry.ActorAutomationRunID),
		nullableActorID(entry.ActorCrossSpaceSyncJobID), nullableActorID(entry.CausedByAutomationProjectID),
		nullableActorID(entry.CausedByAutomationRunID), entry.RequestID, entry.EventType,
		entry.ResourceType, entry.ResourceID, entry.ResourceRevision,
		string(entry.Details), entry.OccurredAt, privateChanges, nullableActorID(entry.ActorWorkItemTypeReuseID)); err != nil {
		return err
	}
	outboxCtx, outboxSpan := otel.GetTracerProvider().Tracer(outboxInstrumentationScope).Start(ctx, "event_outbox.append",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("ones.event.type", entry.EventType),
			attribute.String("ones.resource.type", entry.ResourceType),
			attribute.String("messaging.message.id", entry.EventID),
		),
	)
	defer outboxSpan.End()
	var position int64
	if err := tx.QueryRowContext(outboxCtx, `INSERT INTO event_outbox (event_id, tenant_id, project_id, event_type,
			schema_version, payload, occurred_at, customer_visible, customer_payload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING position`,
		entry.EventID, entry.TenantID, entry.ProjectID, entry.EventType,
		entry.SchemaVersion, string(entry.Payload), entry.OccurredAt, entry.CustomerPayload != nil, customerPayload).Scan(&position); err != nil {
		outboxSpan.RecordError(err)
		outboxSpan.SetStatus(codes.Error, "event_outbox_insert_failed")
		return err
	}
	if err := relayCommitBatch.Add(tx, outboxReference{position: position}); err != nil {
		outboxSpan.RecordError(err)
		outboxSpan.SetStatus(codes.Error, "event_relay_stage_failed")
		return err
	}
	return nil
}

func nullableActorID(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

// EventOriginSQL excludes both direct and system-derived effects of automation runs.
// An independently triggered system action can still start an automation.
const EventOriginSQL = `audit.actor_automation_run_id IS NULL
	AND audit.caused_by_automation_run_id IS NULL AND audit.actor_cross_space_sync_job_id IS NULL`

// SpaceOutboxEntry describes a space event whose audit row has already been
// written in the same transaction.
type SpaceOutboxEntry struct {
	EventID       string
	TenantID      string
	SpaceID       string
	EventType     string
	SchemaVersion int
	Payload       json.RawMessage
	OccurredAt    time.Time
}

// AppendSpaceEventOutbox records the outbox entry in the caller's space audit
// transaction. The managed transaction adds the relay entry at commit.
func AppendSpaceEventOutbox(ctx context.Context, tx *sql.Tx, event SpaceOutboxEntry) error {
	var position int64
	err := tx.QueryRowContext(ctx, `INSERT INTO space_event_outbox
		(event_id, tenant_id, space_id, event_type, schema_version, payload, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING position`,
		event.EventID, event.TenantID, event.SpaceID, event.EventType, event.SchemaVersion, string(event.Payload), event.OccurredAt).Scan(&position)
	if err != nil {
		return err
	}
	return relayCommitBatch.Add(tx, outboxReference{position: position, space: true})
}

type outboxReference struct {
	position int64
	space    bool
}

var relayCommitBatch = platformdb.NewCommitBatch(flushRelayBatch)

func flushRelayBatch(ctx context.Context, tx *sql.Tx, references []outboxReference) error {
	var projectPositions, spacePositions []int64
	for _, reference := range references {
		if reference.space {
			spacePositions = append(spacePositions, reference.position)
		} else {
			projectPositions = append(projectPositions, reference.position)
		}
	}
	ctx, span := otel.GetTracerProvider().Tracer(outboxInstrumentationScope).Start(ctx, "event_relay.enqueue")
	defer span.End()
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	_, err := tx.ExecContext(ctx, `WITH outgoing AS MATERIALIZED (
		SELECT tenant_id, 'project'::text AS scope_kind, project_id AS scope_id,
			position, event_id, event_type, schema_version, occurred_at
		FROM event_outbox WHERE position = ANY($3::bigint[])
		UNION ALL
		SELECT tenant_id, 'space'::text, space_id,
			position, event_id, event_type, schema_version, occurred_at
		FROM space_event_outbox WHERE position = ANY($4::bigint[])
	)`+enqueueRelaySQL, carrier.Get("traceparent"), carrier.Get("tracestate"), projectPositions, spacePositions)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "event_relay_enqueue_failed")
	}
	return err
}

// Both v1 schemas select surviving rows into outgoing after savepoint rollbacks.
// Lock streams in C order and allocate a single interval per stream.
const enqueueRelaySQL = `, allocated AS (
		INSERT INTO event_relay_streams AS stream (tenant_id, scope_kind, scope_id, last_sequence)
		SELECT tenant_id, scope_kind, scope_id, count(*) FROM outgoing
		GROUP BY tenant_id, scope_kind, scope_id
		ORDER BY tenant_id COLLATE "C", scope_kind COLLATE "C", scope_id COLLATE "C"
		ON CONFLICT (tenant_id, scope_kind, scope_id) DO UPDATE
		SET last_sequence = stream.last_sequence + EXCLUDED.last_sequence
		RETURNING tenant_id, scope_kind, scope_id, last_sequence
	)
	INSERT INTO event_relay_queue (tenant_id, scope_kind, scope_id, stream_sequence,
		event_id, event_type, schema_version, occurred_at, outbox_position, trace_parent, trace_state)
	SELECT o.tenant_id, o.scope_kind, o.scope_id,
		a.last_sequence - count(*) OVER stream + row_number() OVER stream_order,
		o.event_id, o.event_type, o.schema_version, o.occurred_at, o.position, NULLIF($1, ''), NULLIF($2, '')
	FROM outgoing o JOIN allocated a USING (tenant_id, scope_kind, scope_id)
	WINDOW stream AS (PARTITION BY o.tenant_id, o.scope_kind, o.scope_id),
		stream_order AS (stream ORDER BY o.position)`

// LockProjectStream returns the committed stream head after fencing concurrent
// allocation, including the project's first event. The caller holds its
// project and authorization locks before calling.
func LockProjectStream(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (int64, error) {
	var sequence int64
	err := tx.QueryRowContext(ctx, `INSERT INTO event_relay_streams AS stream (tenant_id, scope_kind, scope_id, last_sequence)
		VALUES ($1, 'project', $2, 0)
		ON CONFLICT (tenant_id, scope_kind, scope_id) DO UPDATE
		SET last_sequence = stream.last_sequence
		RETURNING last_sequence`, tenantID, projectID).Scan(&sequence)
	return sequence, err
}

const CrossSpaceLinkEventTypesSQL = `('work_item.cross_space_linked', 'work_item.cross_space_unlinked')`

// CustomerOutboxSnapshotSQL opens only the emit-time customer snapshot.
const CustomerOutboxSnapshotSQL = `CASE WHEN o.customer_payload->'event_id' = to_jsonb(o.event_id) THEN o.customer_payload END`

// Automation is project-scoped and does not consume cross-space link signals.
const CustomerOutboxPayloadSQL = `CASE WHEN o.customer_visible AND o.event_type NOT IN ` + CrossSpaceLinkEventTypesSQL + ` THEN
	project_customer_event(o.tenant_id, o.project_id, o.event_type, ` + CustomerOutboxSnapshotSQL + `) END`
