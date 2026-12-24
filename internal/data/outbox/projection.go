package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/eventbus"
)

const brokerEventProjection = "scope-activity-v1"

var brokerStreamName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

// BrokerProjectionHandler applies one verified, deduplicated broker event inside
// the inbox and partition-offset transaction. payload is the committed project
// outbox envelope when available.
type BrokerProjectionHandler func(ctx context.Context, tx *sql.Tx, event eventbusbiz.Event, payload json.RawMessage) error

// ConsumerProjector runs a named projection consumer against the shared
// event_projection_inbox, event_projection_partition_offsets, and
// event_projection_quarantine tables.
type ConsumerProjector struct {
	service  *Service
	consumer string
	apply    BrokerProjectionHandler
}

// NewConsumerProjector returns a projector bound to consumer.
func (s *Service) NewConsumerProjector(consumer string, apply BrokerProjectionHandler) *ConsumerProjector {
	return &ConsumerProjector{service: s, consumer: consumer, apply: apply}
}

// ProjectBrokerEvent accepts committed facts from this database and applies the
// consumer handler atomically with the deduplication inbox.
func (p *ConsumerProjector) ProjectBrokerEvent(ctx context.Context, event eventbusbiz.Event) error {
	if err := event.Validate(); err != nil {
		return err
	}
	if p == nil || p.service == nil || p.service.tx == nil {
		return platformdb.ErrNilDB
	}
	if p.consumer == "" {
		return errors.New("broker projection consumer name is required")
	}
	return p.service.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		return projectConsumerEvent(ctx, tx, p.consumer, event, p.apply)
	})
}

// ProjectBrokerEvent accepts committed facts from this database and updates the
// internal activity counts and deduplication inbox atomically. The largest
// observed sequence is only a high-water mark.
func (s *Service) ProjectBrokerEvent(ctx context.Context, event eventbusbiz.Event) error {
	if err := event.Validate(); err != nil {
		return err
	}
	if s == nil || s.tx == nil {
		return platformdb.ErrNilDB
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		return projectBrokerEvent(ctx, tx, event)
	})
}

func projectBrokerEvent(ctx context.Context, tx *sql.Tx, event eventbusbiz.Event) error {
	return projectConsumerEvent(ctx, tx, brokerEventProjection, event, func(ctx context.Context, tx *sql.Tx, event eventbusbiz.Event, _ json.RawMessage) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO event_projection_counts
			(consumer, tenant_id, scope_kind, scope_id, event_type, event_count, latest_sequence)
			VALUES ($1,$2,$3,$4,$5,1,$6)
			ON CONFLICT (consumer,tenant_id,scope_kind,scope_id,event_type) DO UPDATE
			SET event_count = event_projection_counts.event_count + 1,
				latest_sequence = GREATEST(event_projection_counts.latest_sequence, EXCLUDED.latest_sequence)`,
			brokerEventProjection, event.TenantID, event.ScopeKind, event.ScopeID, event.Type, event.Sequence)
		return err
	})
}

func projectConsumerEvent(ctx context.Context, tx *sql.Tx, consumer string, event eventbusbiz.Event, apply BrokerProjectionHandler) error {
	metadata := []any{consumer, event.TenantID, event.EventID, event.ScopeKind, event.ScopeID, event.Sequence,
		event.Type, event.SchemaVersion, event.OccurredAt}
	// The relay row is committed alongside the domain event. A broker delivery
	// can arrive before its publish acknowledgement is recorded locally.
	var inHistory, inserted bool
	var payload []byte
	err := tx.QueryRowContext(ctx, `WITH canonical AS (
		SELECT q.tenant_id, q.event_id, q.scope_kind, q.scope_id, q.stream_sequence, q.event_type, q.schema_version, q.occurred_at,
			o.payload
		FROM event_relay_queue q
		LEFT JOIN event_outbox o
		  ON q.scope_kind = 'project' AND o.tenant_id = q.tenant_id AND o.project_id = q.scope_id AND o.event_id = q.event_id
		WHERE (q.tenant_id,q.event_id,q.scope_kind,q.scope_id,q.stream_sequence,q.event_type,q.schema_version,q.occurred_at) =
			($2,$3,$4,$5,$6,$7,$8,$9)
	), written AS (
		INSERT INTO event_projection_inbox
			(consumer, tenant_id, event_id, scope_kind, scope_id, sequence, event_type, schema_version, occurred_at)
		SELECT $1, tenant_id, event_id, scope_kind, scope_id, stream_sequence, event_type, schema_version, occurred_at
		FROM canonical ON CONFLICT DO NOTHING RETURNING 1
	)
	SELECT EXISTS (SELECT 1 FROM canonical), EXISTS (SELECT 1 FROM written),
		(SELECT payload FROM canonical LIMIT 1)`, metadata...).Scan(&inHistory, &inserted, &payload)
	if err != nil {
		return err
	}
	if !inHistory {
		return eventbus.ErrBrokerEventOutsideHistory
	}
	if !inserted {
		// The insertion may have waited for a concurrent transaction. A fresh
		// read at READ COMMITTED sees the committed row that caused the conflict.
		var matches bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_projection_inbox
			WHERE (consumer,tenant_id,event_id,scope_kind,scope_id,sequence,event_type,schema_version,occurred_at) =
				($1,$2,$3,$4,$5,$6,$7,$8,$9))`, metadata...).Scan(&matches)
		if err != nil {
			return err
		}
		if !matches {
			return eventbus.ErrBrokerEventConflict
		}
		return nil
	}
	if apply == nil {
		return nil
	}
	return apply(ctx, tx, event, json.RawMessage(payload))
}

// QuarantineBrokerEvent retains the coordinates and a machine reason for a
// rejected delivery. Its input cannot carry an envelope, key or error detail.
func (s *Service) QuarantineBrokerEvent(ctx context.Context, stream string, partition int32, offset int64, reason string) error {
	if !validBrokerStream(stream) || partition < 0 || offset < 0 {
		return errors.New("invalid broker event quarantine coordinates")
	}
	if !validBrokerQuarantineReason(reason) {
		return errors.New("invalid broker event quarantine reason")
	}
	conn, err := s.db()
	if err != nil {
		return err
	}
	source := eventbusbiz.BrokerSource{Topic: stream, TopicID: unboundBrokerTopicID}
	return quarantineBrokerRecord(ctx, conn, source, partition, offset, reason)
}

func validBrokerStream(name string) bool {
	return brokerStreamName.MatchString(name) && name != "." && name != ".."
}

func validBrokerQuarantineReason(reason string) bool {
	switch reason {
	case "invalid_envelope", "invalid_key", "identity_conflict", "outside_history":
		return true
	default:
		return false
	}
}

func quarantineBrokerRecord(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, source eventbusbiz.BrokerSource, partition int32, offset int64, reason string) error {
	return quarantineConsumerRecord(ctx, writer, brokerEventProjection, source, partition, offset, reason)
}

func quarantineConsumerRecord(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, consumer string, source eventbusbiz.BrokerSource, partition int32, offset int64, reason string) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO event_projection_quarantine
		(consumer, stream, cluster_id, topic_id, partition, offset_id, reason) VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (consumer,stream,cluster_id,topic_id,partition,offset_id) DO NOTHING`,
		consumer, source.Topic, source.ClusterID, source.TopicID, partition, offset, reason)
	return err
}
