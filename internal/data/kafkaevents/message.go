package kafkaevents

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

type MessagePublisher struct {
	client *kgo.Client
}

func NewMessagePublisher(ctx context.Context, config Config) (*MessagePublisher, func(), error) {
	options := append(config.producerOptions("ones-event-message-relay"), kgo.ProducerBatchCompression(kgo.NoCompression()))
	client, err := openClient(ctx, "", options)
	if err != nil {
		return nil, nil, err
	}
	return &MessagePublisher{client: client}, client.Close, nil
}

func (publisher *MessagePublisher) Publish(ctx context.Context, destination string, record eventbusbiz.Record) error {
	ctx, span := otel.GetTracerProvider().Tracer(kafkaInstrumentationScope).Start(ctx, "kafka.publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String("messaging.destination.name", destination),
			attribute.String("messaging.operation.type", "publish"),
			attribute.String("messaging.message.id", record.Headers["ce_id"]),
		),
	)
	defer span.End()

	item, err := buildMessageRecord(ctx, destination, record)
	if err != nil {
		span.SetStatus(codes.Error, "invalid_payload")
		return err
	}
	if err := publisher.client.ProduceSync(ctx, item).FirstErr(); err != nil {
		span.SetStatus(codes.Error, "publish_failed")
		return fmt.Errorf("publish Kafka message: %w", err)
	}
	return nil
}

func buildMessageRecord(ctx context.Context, destination string, record eventbusbiz.Record) (*kgo.Record, error) {
	// Trace headers belong to this attempt and must stay out of the stored digest.
	headers := make(propagation.MapCarrier, len(record.Headers)+2)
	maps.Copy(headers, record.Headers)
	propagation.TraceContext{}.Inject(ctx, headers)
	record.Headers = headers
	if record.Size() > eventbusbiz.MaxMessageBytes {
		return nil, eventbusbiz.ErrMessagePayload
	}
	item := &kgo.Record{Topic: destination, Key: []byte(record.Key), Value: record.Payload,
		Headers: make([]kgo.RecordHeader, 0, len(headers))}
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		item.Headers = append(item.Headers, kgo.RecordHeader{Key: name, Value: []byte(headers[name])})
	}
	return item, nil
}
