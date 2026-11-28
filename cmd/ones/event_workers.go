package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"ones.local/backend/internal/eventbus"
	"ones.local/backend/internal/kafkaevents"
	"ones.local/backend/internal/store"
)

type eventPipelineReport struct {
	Postgres    store.EventPipelineInspection `json:"postgres"`
	KafkaStatus string                        `json:"kafkaStatus"`
	Kafka       *kafkaevents.Inspection       `json:"kafka"`
}

func runEventRelay(ctx context.Context, repo *store.Store, config kafkaevents.Config) error {
	publisher, err := kafkaevents.NewPublisher(ctx, config)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer publisher.Close()
	return eventbus.RunRelay(ctx, repo, publisher)
}

func runEventProjection(ctx context.Context, repo *store.Store, config kafkaevents.Config) error {
	consumer, err := kafkaevents.NewConsumer(ctx, config, repo)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer consumer.Close()
	return consumer.Run(ctx)
}

func rebuildEventProjection(ctx context.Context, repo *store.Store, output io.Writer) error {
	result, err := repo.RebuildBrokerProjection(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

func inspectEventPipeline(ctx context.Context, repo *store.Store, config kafkaevents.Config, output io.Writer) error {
	postgresCtx, cancelPostgres := context.WithTimeout(ctx, 8*time.Second)
	postgres, err := repo.InspectEventPipeline(postgresCtx, config.Topic())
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
