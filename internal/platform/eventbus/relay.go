package eventbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// PublishTimeout must be shorter than the queue lease. The relay will retry
// with the same event identity if the publish outcome is uncertain.
const PublishTimeout = 8 * time.Second

const relayInstrumentationScope = "ones.local/backend/internal/eventbus"

var relayDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

type relayMetricSet struct {
	mp       metric.MeterProvider
	duration metric.Float64Histogram
	runs     metric.Int64Counter
	retries  metric.Int64Counter
}

var cachedRelayMetrics atomic.Pointer[relayMetricSet]

func currentRelayMetrics() *relayMetricSet {
	mp := otel.GetMeterProvider()
	if cached := cachedRelayMetrics.Load(); cached != nil && cached.mp == mp {
		return cached
	}
	meter := mp.Meter(relayInstrumentationScope)
	duration, _ := meter.Float64Histogram(
		"ones.worker.execution.duration",
		metric.WithDescription("Background worker execution duration in seconds by worker and outcome."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(relayDurationBuckets...),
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
	next := &relayMetricSet{mp: mp, duration: duration, runs: runs, retries: retries}
	cachedRelayMetrics.Store(next)
	return next
}

type Lease struct {
	Event       Event
	Token       string
	Attempt     int
	TraceParent string
	TraceState  string
}

type RelayQueue interface {
	LeaseEventRelay(context.Context) (*Lease, error)
	CompleteEventRelay(context.Context, Lease) (bool, error)
	RetryEventRelay(context.Context, Lease) (bool, error)
	BlockEventRelay(context.Context, Lease) (bool, error)
}

type Publisher interface {
	Publish(context.Context, Event) error
}

func RunRelay(ctx context.Context, queue RelayQueue, publisher Publisher) error {
	for ctx.Err() == nil {
		worked, err := relayNext(ctx, queue, publisher)
		if ctx.Err() != nil {
			break
		}
		if worked && err == nil {
			continue
		}
		delay := 250 * time.Millisecond
		if err != nil {
			logRelayFailure(ctx, err)
			delay = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	return nil
}

type relayFailure struct {
	stage string
	lease *Lease
	cause error
}

func (e relayFailure) Error() string { return e.cause.Error() }
func (e relayFailure) Unwrap() error { return e.cause }

func logRelayFailure(ctx context.Context, err error) {
	var failure relayFailure
	if !errors.As(err, &failure) {
		return
	}
	attrs := []slog.Attr{slog.String("event", "event.relay_failed"), slog.String("stage", failure.stage),
		slog.String("error_type", fmt.Sprintf("%T", failure.cause))}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	if failure.lease != nil {
		event := failure.lease.Event
		attrs = append(attrs, slog.String("event_id", event.EventID), slog.String("tenant_id", event.TenantID),
			slog.String("scope_kind", event.ScopeKind), slog.String("scope_id", event.ScopeID),
			slog.Int64("sequence", event.Sequence), slog.Int("attempt", failure.lease.Attempt))
	}
	slog.LogAttrs(ctx, slog.LevelWarn, "event relay attempt failed", attrs...)
}

func relayNext(ctx context.Context, queue RelayQueue, publisher Publisher) (worked bool, relayErr error) {
	start := time.Now()
	spanCtx, span := otel.GetTracerProvider().Tracer(relayInstrumentationScope).Start(ctx, "worker.event_relay",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("worker", "event_relay")),
	)
	outcome := "idle"
	defer func() {
		elapsed := time.Since(start)
		span.SetAttributes(attribute.String("outcome", outcome))
		if relayErr != nil {
			span.RecordError(relayErr)
			span.SetStatus(codes.Error, outcome)
		}
		span.End()

		metrics := currentRelayMetrics()
		opt := metric.WithAttributes(
			attribute.String("worker", "event_relay"),
			attribute.String("outcome", outcome),
		)
		if metrics.runs != nil {
			metrics.runs.Add(spanCtx, 1, opt)
		}
		if metrics.duration != nil {
			metrics.duration.Record(spanCtx, elapsed.Seconds(), opt)
		}
	}()

	claimCtx, cancelClaim := context.WithTimeout(spanCtx, PublishTimeout)
	lease, err := queue.LeaseEventRelay(claimCtx)
	cancelClaim()
	if err != nil {
		outcome = "error"
		return false, relayFailure{stage: "claim", cause: err}
	}
	if lease == nil {
		return false, nil
	}
	span.SetAttributes(
		attribute.String("ones.event.type", lease.Event.Type),
		attribute.String("ones.event.scope_kind", lease.Event.ScopeKind),
		attribute.String("messaging.message.id", lease.Event.EventID),
		attribute.Int("ones.relay.attempt", lease.Attempt),
	)
	if err := lease.Event.Validate(); err != nil {
		outcome = "blocked"
		blockCtx, cancelBlock := context.WithTimeout(spanCtx, PublishTimeout)
		defer cancelBlock()
		_, blockErr := queue.BlockEventRelay(blockCtx, *lease)
		return true, relayFailure{stage: "invalid_metadata", cause: errors.Join(err, blockErr)}
	}
	publishParent := spanCtx
	if lease.TraceParent != "" {
		carrier := propagation.MapCarrier{"traceparent": lease.TraceParent, "tracestate": lease.TraceState}
		publishParent = propagation.TraceContext{}.Extract(spanCtx, carrier)
		if origin := trace.SpanContextFromContext(publishParent); origin.IsRemote() {
			span.AddLink(trace.Link{SpanContext: origin})
		}
	}
	publishCtx, cancelPublish := context.WithTimeout(publishParent, PublishTimeout)
	err = publisher.Publish(publishCtx, lease.Event)
	cancelPublish()
	if ctx.Err() != nil {
		outcome = "canceled"
		return true, ctx.Err()
	}
	finishCtx, cancelFinish := context.WithTimeout(spanCtx, PublishTimeout)
	defer cancelFinish()
	if err != nil {
		outcome = "retry"
		if metrics := currentRelayMetrics(); metrics.retries != nil {
			metrics.retries.Add(spanCtx, 1, metric.WithAttributes(
				attribute.String("worker", "event_relay"),
				attribute.String("reason", "publish"),
			))
		}
		_, retryErr := queue.RetryEventRelay(finishCtx, *lease)
		if retryErr != nil {
			outcome = "error"
			return true, relayFailure{stage: "schedule_retry", lease: lease, cause: errors.Join(err, retryErr)}
		}
		return true, relayFailure{stage: "publish", lease: lease, cause: err}
	}
	_, err = queue.CompleteEventRelay(finishCtx, *lease)
	if err != nil {
		outcome = "error"
		if metrics := currentRelayMetrics(); metrics.retries != nil {
			metrics.retries.Add(spanCtx, 1, metric.WithAttributes(
				attribute.String("worker", "event_relay"),
				attribute.String("reason", "complete"),
			))
		}
		return true, relayFailure{stage: "complete", lease: lease, cause: err}
	}
	outcome = "ok"
	return true, nil
}
