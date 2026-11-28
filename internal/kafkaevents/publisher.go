package kafkaevents

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"ones.local/backend/internal/eventbus"
)

type Publisher struct {
	client *kgo.Client
	topic  string
}

func NewPublisher(ctx context.Context, config Config) (*Publisher, error) {
	// The PostgreSQL relay retries an uncertain acknowledgement with the same event ID.
	// Let the attempt end before its lease expires even if Kafka might have stored it.
	options := append(config.clientOptions("ones-event-relay"),
		kgo.RequiredAcks(kgo.AllISRAcks()), kgo.RecordPartitioner(kgo.StickyKeyPartitioner(nil)),
		kgo.AllowIdempotentProduceCancellation(),
		kgo.RecordDeliveryTimeout(eventbus.PublishTimeout), kgo.ProduceRequestTimeout(5*time.Second))
	client, err := openClient(ctx, config.topic, options)
	if err != nil {
		return nil, err
	}
	return &Publisher{client: client, topic: config.topic}, nil
}

func (publisher *Publisher) Close() {
	publisher.client.Close()
}

func (publisher *Publisher) Publish(ctx context.Context, event eventbus.Event) error {
	if err := event.Validate(); err != nil {
		return err
	}
	value, err := json.Marshal(event)
	if err != nil {
		return err
	}
	record := &kgo.Record{Topic: publisher.topic, Key: []byte(event.Key()), Value: value}
	if err := publisher.client.ProduceSync(ctx, record).FirstErr(); err != nil {
		return fmt.Errorf("publish Kafka event: %w", err)
	}
	return nil
}
