package kafkaevents

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

type Publisher struct {
	client *kgo.Client
	topic  string
}

func (config Config) producerOptions(clientID string) []kgo.Opt {
	// The PostgreSQL relay retries an uncertain acknowledgement with the same event ID.
	// Let the attempt end before its lease expires even if Kafka might have stored it.
	return append(config.clientOptions(clientID),
		kgo.RequiredAcks(kgo.AllISRAcks()), kgo.RecordPartitioner(kgo.StickyKeyPartitioner(nil)),
		kgo.AllowIdempotentProduceCancellation(),
		kgo.RecordDeliveryTimeout(eventbusbiz.PublishTimeout), kgo.ProduceRequestTimeout(5*time.Second))
}

func NewPublisher(ctx context.Context, config Config) (*Publisher, func(), error) {
	client, err := openClient(ctx, config.topic, config.producerOptions("ones-event-relay"))
	if err != nil {
		return nil, nil, err
	}
	publisher := &Publisher{client: client, topic: config.topic}
	return publisher, publisher.Close, nil
}

func (publisher *Publisher) Close() {
	publisher.client.Close()
}

func (publisher *Publisher) Publish(ctx context.Context, event eventbusbiz.Event) error {
	if err := event.Validate(); err != nil {
		return err
	}
	spanCtx, span := otel.GetTracerProvider().Tracer(kafkaInstrumentationScope).Start(ctx, "kafka.publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String("messaging.destination.name", publisher.topic),
			attribute.String("messaging.operation.type", "publish"),
			attribute.String("messaging.message.id", event.EventID),
			attribute.String("ones.event.type", event.Type),
			attribute.String("ones.event.scope_kind", event.ScopeKind),
		),
	)
	defer span.End()

	record, err := buildRecord(spanCtx, publisher.topic, event)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "marshal_failed")
		return err
	}
	if err := publisher.client.ProduceSync(spanCtx, record).FirstErr(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish_failed")
		return fmt.Errorf("publish Kafka event: %w", err)
	}
	return nil
}

func buildRecord(ctx context.Context, topic string, event eventbusbiz.Event) (*kgo.Record, error) {
	value, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	record := &kgo.Record{Topic: topic, Key: []byte(event.Key()), Value: value}
	injectRecordTraceContext(ctx, record)
	return record, nil
}
