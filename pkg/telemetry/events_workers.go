package telemetry

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	eventInstrumentationScope  = "github.com/AsterLabsHQ/aster-server/pkg/telemetry/events"
	workerInstrumentationScope = "github.com/AsterLabsHQ/aster-server/pkg/telemetry/workers"
	backlogProbeTimeout        = 2 * time.Second
)

var workerDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

// QueueBacklog represents the pending event count and oldest unprocessed age in
// seconds for a single event queue.
type QueueBacklog struct {
	Count            int64
	OldestAgeSeconds float64
}

// EventBacklogSnapshot describes unpublished relay events and paused inbox work.
type EventBacklogSnapshot struct {
	Relay QueueBacklog
	// InboxQuarantine counts only current v2 pauses. Historical v1 failures never pause consumption.
	InboxQuarantine QueueBacklog
}

// EventBacklogProbe reads a single database's event backlog without claiming work.
type EventBacklogProbe func(ctx context.Context) (EventBacklogSnapshot, error)

// RegisterEventBacklogObserver reports counts and oldest ages for both event queues.
func RegisterEventBacklogObserver(mp metric.MeterProvider, probe EventBacklogProbe) (metric.Registration, error) {
	return registerEventBacklogObserver(mp, probe, attribute.String(AttrBacklogDatabase, defaultBacklogDatabase))
}

func registerEventBacklogObserver(mp metric.MeterProvider, probe EventBacklogProbe, database attribute.KeyValue) (metric.Registration, error) {
	if probe == nil {
		return nil, errors.New("telemetry: nil EventBacklogProbe")
	}
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	meter := mp.Meter(eventInstrumentationScope)

	countGauge, err := meter.Int64ObservableGauge(
		"ones.event.backlog.count",
		metric.WithDescription("Unpublished relay events or paused inbox entries."),
		metric.WithUnit("{event}"),
	)
	if err != nil {
		return nil, err
	}
	ageGauge, err := meter.Float64ObservableGauge(
		"ones.event.backlog.oldest_age_seconds",
		metric.WithDescription("Age of the oldest unpublished relay event or inbox pause."),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}

	relayOpt := metric.WithAttributes(database, attribute.String(AttrQueue, "relay"))
	inboxOpt := metric.WithAttributes(database, attribute.String(AttrQueue, "inbox_quarantine"))

	return meter.RegisterCallback(
		func(ctx context.Context, observer metric.Observer) error {
			probeCtx, cancel := context.WithTimeout(ctx, backlogProbeTimeout)
			defer cancel()
			snapshot, err := probe(probeCtx)
			if err != nil {
				// Avoid failing the entire OTel metric scrape on transient DB errors.
				return nil
			}
			observer.ObserveInt64(countGauge, max(0, snapshot.Relay.Count), relayOpt)
			observer.ObserveFloat64(ageGauge, max(0, snapshot.Relay.OldestAgeSeconds), relayOpt)
			observer.ObserveInt64(countGauge, max(0, snapshot.InboxQuarantine.Count), inboxOpt)
			observer.ObserveFloat64(ageGauge, max(0, snapshot.InboxQuarantine.OldestAgeSeconds), inboxOpt)
			return nil
		},
		countGauge, ageGauge,
	)
}

// WorkerInstruments records low-cardinality worker metrics and spans.
type WorkerInstruments struct {
	tracer   trace.Tracer
	duration metric.Float64Histogram
	runs     metric.Int64Counter
	retries  metric.Int64Counter
	runnable metric.Int64Gauge
}

type cachedWorkerInstruments struct {
	mp   metric.MeterProvider
	tp   trace.TracerProvider
	inst *WorkerInstruments
}

var globalWorkerInstruments atomic.Pointer[cachedWorkerInstruments]

// NewWorkerInstruments creates worker OTel metrics and tracing handles.
func NewWorkerInstruments(mp metric.MeterProvider, tp trace.TracerProvider) *WorkerInstruments {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	meter := mp.Meter(workerInstrumentationScope)
	duration, _ := meter.Float64Histogram(
		"ones.worker.execution.duration",
		metric.WithDescription("Background worker execution duration in seconds by worker and outcome."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(workerDurationBuckets...),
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
	runnable, _ := meter.Int64Gauge("ones.worker.runnable_observed",
		metric.WithDescription("Whether the last successful automation polling probe observed at least one runnable job."),
		metric.WithUnit("1"))
	return &WorkerInstruments{
		tracer:   tp.Tracer(workerInstrumentationScope),
		duration: duration,
		runs:     runs,
		retries:  retries,
		runnable: runnable,
	}
}

func defaultWorkerInstruments() *WorkerInstruments {
	mp := otel.GetMeterProvider()
	tp := otel.GetTracerProvider()
	if cached := globalWorkerInstruments.Load(); cached != nil &&
		sameProvider(cached.mp, mp) && sameProvider(cached.tp, tp) {
		return cached.inst
	}
	inst := NewWorkerInstruments(mp, tp)
	globalWorkerInstruments.Store(&cachedWorkerInstruments{mp: mp, tp: tp, inst: inst})
	return inst
}

// StartSpan begins an internal span for a background worker iteration.
func (w *WorkerInstruments) StartSpan(ctx context.Context, workerName string) (context.Context, trace.Span) {
	if w == nil {
		w = defaultWorkerInstruments()
	}
	name := SanitizeLabel(workerName, "unknown")
	return w.tracer.Start(ctx, "worker."+name,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String(AttrWorker, name)),
	)
}

// FinishSpan records outcome status on a worker span and ends it.
func (w *WorkerInstruments) FinishSpan(span trace.Span, outcome string, err error) {
	if span == nil {
		return
	}
	span.SetAttributes(attribute.String(AttrOutcome, SanitizeLabel(outcome, "unknown")))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, SanitizeLabel(outcome, "error"))
	}
	span.End()
}

// RecordRun records execution duration and run count for a background worker.
func (w *WorkerInstruments) RecordRun(ctx context.Context, workerName string, elapsed time.Duration, outcome string) {
	if w == nil {
		w = defaultWorkerInstruments()
	}
	attrs := SanitizeMetricAttributes(
		attribute.String(AttrWorker, SanitizeLabel(workerName, "unknown")),
		attribute.String(AttrOutcome, SanitizeLabel(outcome, "unknown")),
	)
	opt := metric.WithAttributes(attrs...)
	if w.runs != nil {
		w.runs.Add(ctx, 1, opt)
	}
	if w.duration != nil {
		w.duration.Record(ctx, elapsed.Seconds(), opt)
	}
}

// RecordRetry increments the worker retry counter with bounded labels.
func (w *WorkerInstruments) RecordRetry(ctx context.Context, workerName, reason string) {
	if w == nil {
		w = defaultWorkerInstruments()
	}
	attrs := SanitizeMetricAttributes(
		attribute.String(AttrWorker, SanitizeLabel(workerName, "unknown")),
		attribute.String(AttrReason, SanitizeLabel(reason, "error")),
	)
	if w.retries != nil {
		w.retries.Add(ctx, 1, metric.WithAttributes(attrs...))
	}
}

// StartWorkerSpan begins a background worker span using the global OpenTelemetry provider.
func StartWorkerSpan(ctx context.Context, workerName string) (context.Context, trace.Span) {
	return defaultWorkerInstruments().StartSpan(ctx, workerName)
}

// FinishWorkerSpan finishes a background worker span with outcome status.
func FinishWorkerSpan(span trace.Span, outcome string, err error) {
	defaultWorkerInstruments().FinishSpan(span, outcome, err)
}

// RecordWorkerRun records worker execution metrics using the global OpenTelemetry provider.
func RecordWorkerRun(ctx context.Context, workerName string, elapsed time.Duration, outcome string) {
	defaultWorkerInstruments().RecordRun(ctx, workerName, elapsed, outcome)
}

// RecordWorkerRetry increments the global worker retry counter.
func RecordWorkerRetry(ctx context.Context, workerName, reason string) {
	defaultWorkerInstruments().RecordRetry(ctx, workerName, reason)
}

// RecordWorkerRunnable records a bounded eligibility observation from a real poll.
func RecordWorkerRunnable(ctx context.Context, queue string, found bool) {
	switch queue {
	case "automation_event", "automation_deadline", "automation_recurring_deadline",
		"automation_dwell", "automation_collection", "automation_metric_digest":
	default:
		return
	}
	if runnable := defaultWorkerInstruments().runnable; runnable != nil {
		value := int64(0)
		if found {
			value = 1
		}
		runnable.Record(ctx, value, metric.WithAttributes(attribute.String(AttrQueue, queue)))
	}
}
