package outbox

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// AppendMessageTx stages a message for the end of the caller's managed
// transaction. There it gets its sequence and enters the outbox and the queue.
//
// A domain message is numbered within its aggregate. A copy for the project
// stream names its domain message in OriginID, and takes over the sequence of
// that message, which the same transaction must have staged. A marker carries
// its generation.
func AppendMessageTx(tx *sql.Tx, message eventbusbiz.Message) error {
	if err := message.ValidateContent(); err != nil {
		return err
	}
	marker := message.Destination == eventbusbiz.ProjectStreamTopic && message.OriginID == ""
	if marker != (message.Sequence > 0) {
		return fmt.Errorf("%w: only a marker brings its sequence", eventbusbiz.ErrMessageMetadata)
	}
	return messageCommitBatch.Add(tx, message)
}

const traceParentSize = len("traceparent") + len("00-00000000000000000000000000000000-0000000000000000-00")

var messageCommitBatch = platformdb.NewCommitBatch(flushMessages)

type messageStream struct {
	tenantID, source, destination, key string
}

func streamOf(message eventbusbiz.Message) messageStream {
	return messageStream{message.TenantID, message.Source, message.Destination, message.Key()}
}

type messageOrigin struct{ tenantID, source, id string }

func flushMessages(ctx context.Context, tx *sql.Tx, messages []eventbusbiz.Message) error {
	if len(messages) == 0 {
		return nil
	}
	ctx, span := otel.GetTracerProvider().Tracer(outboxInstrumentationScope).Start(ctx, "event_message.enqueue",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.Int("messaging.batch.message_count", len(messages))))
	defer span.End()
	err := enqueueMessages(ctx, tx, messages)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "event_message_enqueue_failed")
	}
	return err
}

func enqueueMessages(ctx context.Context, tx *sql.Tx, messages []eventbusbiz.Message) error {
	positions, err := allocateMessages(ctx, tx, messages)
	if err != nil {
		return err
	}
	messages, err = sequenceMessages(messages, positions)
	if err != nil {
		return err
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	traceParent, traceState := carrier.Get("traceparent"), carrier.Get("tracestate")
	traceSize := 0
	for name, value := range carrier {
		traceSize += len(name) + len(value)
	}
	// The relay adds a trace header also when this transaction has no trace.
	traceSize = max(traceSize, traceParentSize)
	var tenants, sources, ids, destinations, keys, projects, headers []string
	var payloads, digests [][]byte
	for _, message := range messages {
		record, err := message.Record()
		if err != nil {
			return err
		}
		if record.Size()+traceSize > eventbusbiz.MaxMessageBytes {
			return fmt.Errorf("%w: message %s is too large", eventbusbiz.ErrMessagePayload, message.ID)
		}
		encoded, err := json.Marshal(record.Headers)
		if err != nil {
			return err
		}
		digest := record.Digest()
		tenants = append(tenants, message.TenantID)
		sources = append(sources, message.Source)
		ids = append(ids, message.ID)
		destinations = append(destinations, message.Destination)
		keys = append(keys, record.Key)
		projects = append(projects, message.ProjectID)
		headers = append(headers, string(encoded))
		// A message without fields has an empty payload, which is not NULL.
		payloads = append(payloads, append([]byte{}, record.Payload...))
		digests = append(digests, digest[:])
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_outbox_v2
		(tenant_id, source, event_id, destination, partition_key, project_id, headers, payload, digest)
		SELECT tenant_id, source, event_id, destination, partition_key, NULLIF(project_id, ''), headers::jsonb, payload, digest
		FROM unnest($1::text[], $2::text[], $3::uuid[], $4::text[], $5::text[], $6::text[], $7::text[], $8::bytea[], $9::bytea[])
			AS message(tenant_id, source, event_id, destination, partition_key, project_id, headers, payload, digest)`,
		tenants, sources, ids, destinations, keys, projects, headers, payloads, digests); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO event_relay_queue_v2
		(tenant_id, source, destination, partition_key, stream_sequence, event_id, trace_parent, trace_state)
		SELECT tenant_id, source, destination, partition_key, stream_sequence, event_id, NULLIF($7, ''), NULLIF($8, '')
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::bigint[], $6::uuid[])
			AS message(tenant_id, source, destination, partition_key, stream_sequence, event_id)`,
		tenants, sources, destinations, keys, positions, ids, traceParent, traceState)
	return err
}

// allocateMessages returns the place of each message in its stream. Streams are
// locked in one order, so that transactions with common streams do not deadlock.
func allocateMessages(ctx context.Context, tx *sql.Tx, messages []eventbusbiz.Message) ([]int64, error) {
	counts := make(map[messageStream]int64)
	for _, message := range messages {
		counts[streamOf(message)]++
	}
	var tenants, sources, destinations, keys []string
	var added []int64
	for stream, count := range counts {
		tenants = append(tenants, stream.tenantID)
		sources = append(sources, stream.source)
		destinations = append(destinations, stream.destination)
		keys = append(keys, stream.key)
		added = append(added, count)
	}
	rows, err := tx.QueryContext(ctx, `INSERT INTO event_relay_streams_v2 AS stream
		(tenant_id, source, destination, partition_key, last_sequence)
		SELECT tenant_id, source, destination, partition_key, added
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::bigint[])
			AS incoming(tenant_id, source, destination, partition_key, added)
		ORDER BY tenant_id COLLATE "C", source COLLATE "C", destination COLLATE "C", partition_key COLLATE "C"
		ON CONFLICT (tenant_id, source, destination, partition_key) DO UPDATE
		SET last_sequence = stream.last_sequence + EXCLUDED.last_sequence
		RETURNING tenant_id, source, destination, partition_key, last_sequence`,
		tenants, sources, destinations, keys, added)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	next := make(map[messageStream]int64, len(counts))
	for rows.Next() {
		var stream messageStream
		var last int64
		if err := rows.Scan(&stream.tenantID, &stream.source, &stream.destination, &stream.key, &last); err != nil {
			return nil, err
		}
		next[stream] = last - counts[stream]
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(next) != len(counts) {
		return nil, errors.New("event message streams were not allocated")
	}
	positions := make([]int64, len(messages))
	for i, message := range messages {
		stream := streamOf(message)
		next[stream]++
		positions[i] = next[stream]
	}
	return positions, nil
}

func sequenceMessages(messages []eventbusbiz.Message, positions []int64) ([]eventbusbiz.Message, error) {
	messages = slices.Clone(messages)
	origins := make(map[messageOrigin]int64)
	for i, message := range messages {
		if message.Destination != eventbusbiz.ProjectStreamTopic {
			messages[i].Sequence = positions[i]
			origins[messageOrigin{message.TenantID, message.Source, message.ID}] = positions[i]
		}
	}
	for i, message := range messages {
		messages[i].Sequence = cmp.Or(messages[i].Sequence, origins[messageOrigin{message.TenantID, message.Source, message.OriginID}])
		if messages[i].Sequence == 0 {
			return nil, fmt.Errorf("%w: the domain message %s is not in this transaction", eventbusbiz.ErrMessageMetadata, message.OriginID)
		}
	}
	return messages, nil
}
