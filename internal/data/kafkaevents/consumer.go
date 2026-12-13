package kafkaevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

const (
	pollTimeout   = 5 * time.Second
	storeTimeout  = 10 * time.Second
	commitTimeout = 8 * time.Second
	maxEventBytes = 16 << 10
)

var projectionDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

type projectionMetricSet struct {
	mp       metric.MeterProvider
	duration metric.Float64Histogram
	runs     metric.Int64Counter
	retries  metric.Int64Counter
}

var cachedProjectionMetrics atomic.Pointer[projectionMetricSet]

func currentProjectionMetrics() *projectionMetricSet {
	mp := otel.GetMeterProvider()
	if cached := cachedProjectionMetrics.Load(); cached != nil && cached.mp == mp {
		return cached
	}
	meter := mp.Meter(kafkaInstrumentationScope)
	duration, _ := meter.Float64Histogram(
		"ones.worker.execution.duration",
		metric.WithDescription("Background worker execution duration in seconds by worker and outcome."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(projectionDurationBuckets...),
	)
	runs, _ := meter.Int64Counter(
		"ones.worker.runs",
		metric.WithDescription("Total background worker execution attempts by worker and outcome."),
		metric.WithUnit("{run}"),
	)
	retries, _ := meter.Int64Counter(
		"ones.worker.retries",
		metric.WithDescription("Total background worker retries/failures scheduled for retry by worker and reason."),
		metric.WithUnit("{retry}"),
	)
	next := &projectionMetricSet{mp: mp, duration: duration, runs: runs, retries: retries}
	cachedProjectionMetrics.Store(next)
	return next
}

type Projector interface {
	CheckBrokerOffsets(context.Context, eventbusbiz.BrokerSource, map[int32]int64) error
	ApplyBrokerRecord(context.Context, eventbusbiz.BrokerRecord) (quarantineReason string, err error)
}

type Consumer struct {
	client            *kgo.Client
	projector         Projector
	source            eventbusbiz.BrokerSource
	assignmentFailure chan error
}

func NewConsumer(ctx context.Context, config Config, projector Projector) (*Consumer, func(), error) {
	consumer := &Consumer{projector: projector, assignmentFailure: make(chan error, 1)}
	options := append(config.clientOptions("ones-event-projection"), kgo.ConsumerGroup(config.group),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()), kgo.ConsumeResetOffset(kgo.NoResetOffset()),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(),
		kgo.AdjustFetchOffsetsFn(consumer.checkAssignment),
		kgo.FetchMaxWait(time.Second), kgo.FetchMaxBytes(1<<20))
	client, err := kgo.NewClient(options...)
	if err != nil {
		return nil, nil, fmt.Errorf("configure Kafka projection client: %w", err)
	}
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	source, err := readProjectionSource(probe, client, config.topic, config.group)
	if err != nil {
		client.Close()
		return nil, nil, err
	}
	consumer.client, consumer.source = client, source
	// Subscribe only after the assignment callback can read the source identity.
	client.AddConsumeTopics(config.topic)
	return consumer, consumer.Close, nil
}

func (consumer *Consumer) Close() {
	consumer.client.CloseAllowingRebalance()
}

func (consumer *Consumer) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := consumer.consumeNext(ctx); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

func (consumer *Consumer) consumeNext(ctx context.Context) error {
	poll, cancelPoll := context.WithTimeout(ctx, pollTimeout)
	fetches := consumer.client.PollRecords(poll, 1)
	cancelPoll()
	defer consumer.client.AllowRebalance()
	select {
	case err := <-consumer.assignmentFailure:
		var ahead *eventbusbiz.BrokerOffsetAheadError
		if errors.As(err, &ahead) {
			slog.ErrorContext(ctx, "broker offset ahead of PostgreSQL projection", "event", "event.projection_offset_ahead", "stage", "assignment",
				"topic", consumer.source.Topic, "consumer_group", consumer.source.GroupID, "partition", ahead.Partition,
				"committed_offset", ahead.Committed, "durable_offset", ahead.Durable)
		} else {
			slog.ErrorContext(ctx, "Kafka projection assignment could not be validated", "event", "event.projection_failed", "stage", "assignment",
				"topic", consumer.source.Topic, "consumer_group", consumer.source.GroupID, "error_type", fmt.Sprintf("%T", err))
		}
		return err
	default:
	}
	for _, failure := range fetches.Errors() {
		if !errors.Is(failure.Err, context.DeadlineExceeded) {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "event projection failed", "event", "event.projection_failed", "stage", "fetch",
					"topic", failure.Topic, "partition", failure.Partition, "error_type", fmt.Sprintf("%T", failure.Err))
			}
			return fmt.Errorf("fetch Kafka event from %s partition %d: %w", failure.Topic, failure.Partition, failure.Err)
		}
	}
	records := fetches.RecordIter()
	if records.Done() {
		return nil
	}
	record := records.Next()
	write, cancelWrite := context.WithTimeout(ctx, storeTimeout)
	err := projectRecord(write, consumer.projector, consumer.source, record)
	cancelWrite()
	if err != nil {
		logProjectionFailure(ctx, record, "store", err)
		return fmt.Errorf("store Kafka event at %s/%d/%d: %w", record.Topic, record.Partition, record.Offset, err)
	}
	// Keep the assignment while storing and committing this offset. On either
	// failure, stop before polling a later offset from the same partition.
	commit, cancelCommit := context.WithTimeout(ctx, commitTimeout)
	defer cancelCommit()
	if err := consumer.client.CommitRecords(commit, record); err != nil {
		logProjectionFailure(ctx, record, "commit", err)
		return fmt.Errorf("commit Kafka event offset %s/%d/%d: %w", record.Topic, record.Partition, record.Offset, err)
	}
	return nil
}

func readProjectionSource(ctx context.Context, client kmsg.Requestor, topic, group string) (eventbusbiz.BrokerSource, error) {
	request := kmsg.NewPtrMetadataRequest()
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
	request.AllowAutoTopicCreation = false
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return eventbusbiz.BrokerSource{}, fmt.Errorf("read Kafka projection source: %w", err)
	}
	if response.ClusterID == nil || *response.ClusterID == "" || len(response.Topics) != 1 ||
		response.Topics[0].Topic == nil || *response.Topics[0].Topic != topic {
		return eventbusbiz.BrokerSource{}, errors.New("Kafka cluster and topic identity are required for projection")
	}
	metadata := response.Topics[0]
	if err := kerr.ErrorForCode(metadata.ErrorCode); err != nil {
		return eventbusbiz.BrokerSource{}, fmt.Errorf("read Kafka projection topic: %w", err)
	}
	topicID := uuid.UUID(metadata.TopicID)
	if topicID == uuid.Nil || len(metadata.Partitions) == 0 {
		return eventbusbiz.BrokerSource{}, errors.New("Kafka projection topic lacks an ID or partitions")
	}
	return eventbusbiz.BrokerSource{ClusterID: *response.ClusterID, TopicID: topicID.String(), Topic: topic, GroupID: group}, nil
}

func (consumer *Consumer) checkAssignment(ctx context.Context, offsets map[string]map[int32]kgo.Offset) (map[string]map[int32]kgo.Offset, error) {
	check, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	source, err := readProjectionSource(check, consumer.client, consumer.source.Topic, consumer.source.GroupID)
	if err == nil && source != consumer.source {
		err = errors.New("Kafka projection source changed while joining the group")
	}
	if err == nil {
		committed := make(map[int32]int64, len(offsets[consumer.source.Topic]))
		for partition, offset := range offsets[consumer.source.Topic] {
			if next := offset.EpochOffset().Offset; next >= 0 {
				committed[partition] = next
			}
		}
		err = consumer.projector.CheckBrokerOffsets(check, consumer.source, committed)
	}
	if err != nil && ctx.Err() == nil {
		select {
		case consumer.assignmentFailure <- err:
		default:
		}
	}
	return offsets, err
}

func logProjectionFailure(ctx context.Context, record *kgo.Record, stage string, err error) {
	if ctx.Err() == nil {
		attrs := []slog.Attr{
			slog.String("event", "event.projection_failed"),
			slog.String("stage", stage),
			slog.String("topic", record.Topic),
			slog.Int("partition", int(record.Partition)),
			slog.Int64("offset", record.Offset),
			slog.String("error_type", fmt.Sprintf("%T", err)),
		}
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
		}
		slog.LogAttrs(ctx, slog.LevelError, "event projection failed", attrs...)
	}
}

func projectRecord(ctx context.Context, projector Projector, source eventbusbiz.BrokerSource, record *kgo.Record) (projectErr error) {
	start := time.Now()
	parentCtx := extractRecordTraceContext(ctx, record)
	spanCtx, span := otel.GetTracerProvider().Tracer(kafkaInstrumentationScope).Start(parentCtx, "kafka.consume",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String("messaging.destination.name", record.Topic),
			attribute.String("messaging.operation.type", "process"),
			attribute.Int("messaging.kafka.destination.partition", int(record.Partition)),
			attribute.Int64("messaging.kafka.message.offset", record.Offset),
		),
	)
	outcome := "ok"
	defer func() {
		elapsed := time.Since(start)
		span.SetAttributes(attribute.String("outcome", outcome))
		if projectErr != nil {
			span.RecordError(projectErr)
			span.SetStatus(codes.Error, outcome)
		}
		span.End()

		metrics := currentProjectionMetrics()
		opt := metric.WithAttributes(
			attribute.String("worker", "event_projection"),
			attribute.String("outcome", outcome),
		)
		if metrics.runs != nil {
			metrics.runs.Add(spanCtx, 1, opt)
		}
		if metrics.duration != nil {
			metrics.duration.Record(spanCtx, elapsed.Seconds(), opt)
		}
		if projectErr != nil && metrics.retries != nil {
			metrics.retries.Add(spanCtx, 1, metric.WithAttributes(
				attribute.String("worker", "event_projection"),
				attribute.String("reason", "store"),
			))
		}
	}()

	if record.Topic != source.Topic {
		outcome = "error"
		return errors.New("Kafka record does not match the projection topic")
	}
	event, reason := decodeRecord(record)
	if event.EventID != "" {
		span.SetAttributes(
			attribute.String("messaging.message.id", event.EventID),
			attribute.String("ones.event.type", event.Type),
		)
	}
	reason, err := projector.ApplyBrokerRecord(spanCtx, eventbusbiz.BrokerRecord{
		Source: source, Partition: record.Partition, Offset: record.Offset, Event: event, QuarantineReason: reason,
	})
	if err != nil {
		outcome = "error"
		return err
	}
	if reason != "" {
		outcome = "quarantined"
		attrs := []slog.Attr{
			slog.String("event", "event.quarantined"),
			slog.String("topic", record.Topic),
			slog.Int("partition", int(record.Partition)),
			slog.Int64("offset", record.Offset),
			slog.String("reason", reason),
		}
		if sc := trace.SpanContextFromContext(spanCtx); sc.IsValid() {
			attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
		}
		slog.LogAttrs(spanCtx, slog.LevelWarn, "event quarantined", attrs...)
	}
	return nil
}

func decodeRecord(record *kgo.Record) (eventbusbiz.Event, string) {
	var event eventbusbiz.Event
	if len(record.Value) == 0 || len(record.Value) > maxEventBytes {
		return event, "invalid_envelope"
	}
	decoder := json.NewDecoder(bytes.NewReader(record.Value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&event); err != nil {
		return eventbusbiz.Event{}, "invalid_envelope"
	}
	if err := decoder.Decode(new(any)); err != io.EOF || event.Validate() != nil {
		return eventbusbiz.Event{}, "invalid_envelope"
	}
	if !bytes.Equal(record.Key, []byte(event.Key())) {
		return eventbusbiz.Event{}, "invalid_key"
	}
	return event, ""
}
