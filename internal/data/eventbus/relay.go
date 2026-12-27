package eventbus

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry/pglog"
)

const relayInstrumentationScope = "github.com/AsterLabsHQ/aster-server/internal/eventbus"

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

func RunRelay(ctx context.Context, queue eventbusbiz.RelayQueue, publisher eventbusbiz.Publisher) error {
	return runRelay(ctx, func(ctx context.Context) (bool, error) {
		return relayNext(ctx, queue, publisher)
	})
}

func runRelay(ctx context.Context, next func(context.Context) (bool, error)) error {
	for ctx.Err() == nil {
		worked, err := next(ctx)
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
	stage   string
	worker  string
	lease   *eventbusbiz.Lease
	message *eventbusbiz.MessageLease
	cause   error
}

func (e relayFailure) Error() string { return e.cause.Error() }

func (e relayFailure) Unwrap() error { return e.cause }

func logRelayFailure(ctx context.Context, err error) {
	var failure relayFailure
	if !errors.As(err, &failure) {
		return
	}
	attrs := []slog.Attr{slog.String("event", "event.relay_failed"), slog.String("stage", failure.stage)}
	attrs = append(attrs, telemetry.ErrorLogAttrs(failure.cause, pglog.Details)...)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	if failure.lease != nil {
		event := failure.lease.Event
		attrs = append(attrs, slog.String("event_id", event.EventID), slog.String("tenant_id", event.TenantID),
			slog.String("scope_kind", event.ScopeKind), slog.String("scope_id", event.ScopeID),
			slog.Int64("sequence", event.Sequence), slog.Int("attempt", failure.lease.Attempt))
	}
	if failure.worker != "" {
		attrs = append(attrs, slog.String("worker", failure.worker))
	}
	if m := failure.message; m != nil {
		attrs = append(attrs, slog.String("event_id", m.EventID), slog.String("tenant_id", m.TenantID),
			slog.String("source", m.Source), slog.String("destination", m.Destination),
			slog.Int64("sequence", m.StreamSequence), slog.Int("attempt", m.Attempt))
	}
	slog.LogAttrs(ctx, slog.LevelWarn, "event relay attempt failed", attrs...)
}

func relayPublishContext(ctx context.Context, span trace.Span, parent, state string) (context.Context, context.CancelFunc) {
	if parent != "" {
		carrier := propagation.MapCarrier{"traceparent": parent, "tracestate": state}
		ctx = propagation.TraceContext{}.Extract(ctx, carrier)
		if origin := trace.SpanContextFromContext(ctx); origin.IsRemote() {
			span.AddLink(trace.Link{SpanContext: origin})
		}
	}
	return context.WithTimeout(ctx, eventbusbiz.PublishTimeout)
}

func relayNext(ctx context.Context, queue eventbusbiz.RelayQueue, publisher eventbusbiz.Publisher) (worked bool, relayErr error) {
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

	claimCtx, cancelClaim := context.WithTimeout(spanCtx, eventbusbiz.PublishTimeout)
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
		blockCtx, cancelBlock := context.WithTimeout(spanCtx, eventbusbiz.PublishTimeout)
		defer cancelBlock()
		_, blockErr := queue.BlockEventRelay(blockCtx, *lease)
		return true, relayFailure{stage: "invalid_metadata", cause: errors.Join(err, blockErr)}
	}
	publishCtx, cancelPublish := relayPublishContext(spanCtx, span, lease.TraceParent, lease.TraceState)
	err = publisher.Publish(publishCtx, lease.Event)
	cancelPublish()
	if ctx.Err() != nil {
		outcome = "canceled"
		return true, ctx.Err()
	}
	finishCtx, cancelFinish := context.WithTimeout(spanCtx, eventbusbiz.PublishTimeout)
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
