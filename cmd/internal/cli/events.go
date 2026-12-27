package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

type eventPipelineReport struct {
	Postgres    outbox.EventPipelineInspection `json:"postgres"`
	KafkaStatus string                         `json:"kafkaStatus"`
	Kafka       *kafkaevents.Inspection        `json:"kafka"`
}

func runEventRelay(ctx context.Context, events *outbox.Service, config kafkaevents.Config) error {
	publisher, cleanup, err := wireEventPublisher(ctx, config)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer cleanup()
	return eventbus.RunRelay(ctx, events, publisher)
}

func runMessageRelay(ctx context.Context, events *outbox.Service, config kafkaevents.Config) error {
	publisher, cleanup, err := wireMessagePublisher(ctx, config)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer cleanup()
	return eventbus.RunMessageRelay(ctx, events, publisher)
}

func runEventProjection(ctx context.Context, events *outbox.Service, config kafkaevents.Config) error {
	consumer, cleanup, err := wireEventConsumer(ctx, config, events)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer cleanup()
	return consumer.Run(ctx)
}

func rebuildEventProjection(ctx context.Context, events *outbox.Service, output io.Writer) error {
	result, err := events.RebuildBrokerProjection(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

func inspectEventPipeline(ctx context.Context, events *outbox.Service, config kafkaevents.Config, output io.Writer) error {
	postgresCtx, cancelPostgres := context.WithTimeout(ctx, 8*time.Second)
	postgres, err := events.InspectEventPipeline(postgresCtx, config.Topic())
	cancelPostgres()
	if err != nil {
		return fmt.Errorf("inspect PostgreSQL event pipeline: %w", err)
	}

	report := eventPipelineReport{Postgres: postgres, KafkaStatus: "unavailable"}
	kafkaCtx, cancelKafka := context.WithTimeout(ctx, 12*time.Second)
	kafka, kafkaErr := kafkaevents.Inspect(kafkaCtx, config)
	cancelKafka()
	if kafkaErr == nil {
		report.Kafka = &kafka
		report.KafkaStatus = "available"
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("write event pipeline report: %w", err)
	}
	if kafkaErr != nil {
		return fmt.Errorf("inspect Kafka event pipeline: %w", kafkaErr)
	}
	return nil
}
