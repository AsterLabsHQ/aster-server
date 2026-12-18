package eventbus

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

type relayTestQueue struct {
	lease       *eventbusbiz.Lease
	completed   int
	retried     int
	blocked     int
	completeErr error
}

func (queue *relayTestQueue) LeaseEventRelay(context.Context) (*eventbusbiz.Lease, error) {
	return queue.lease, nil
}

func (queue *relayTestQueue) CompleteEventRelay(context.Context, eventbusbiz.Lease) (bool, error) {
	queue.completed++
	return queue.completeErr == nil, queue.completeErr
}

func (queue *relayTestQueue) RetryEventRelay(context.Context, eventbusbiz.Lease) (bool, error) {
	queue.retried++
	return true, nil
}

func (queue *relayTestQueue) BlockEventRelay(context.Context, eventbusbiz.Lease) (bool, error) {
	queue.blocked++
	return true, nil
}

type relayTestPublisher func(context.Context, eventbusbiz.Event) error

func (publish relayTestPublisher) Publish(ctx context.Context, event eventbusbiz.Event) error {
	return publish(ctx, event)
}

func TestRelayBlocksInvalidMetadataWithoutPublishing(t *testing.T) {
	queue := &relayTestQueue{lease: &eventbusbiz.Lease{Event: eventbusbiz.Event{EventID: "invalid"}, Token: "first", Attempt: 1}}
	publish := relayTestPublisher(func(context.Context, eventbusbiz.Event) error {
		t.Fatal("invalid metadata reached the broker")
		return nil
	})
	worked, err := relayNext(t.Context(), queue, publish)
	if !worked || err == nil || queue.blocked != 1 || queue.completed != 0 || queue.retried != 0 {
		t.Fatalf("invalid metadata did not block the stream: %t, %v, %#v", worked, err, queue)
	}
}

func TestEventKeyEscapesLegacyScopeIdentity(t *testing.T) {
	event := eventbusbiz.Event{EventID: "legacy", TenantID: "旧/租户%", ScopeKind: eventbusbiz.SpaceScope, ScopeID: "space/old",
		Type: "space.config_published", SchemaVersion: 1, Sequence: 1, OccurredAt: time.Unix(1, 0)}
	if err := event.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := event.Key(); got != "%E6%97%A7%2F%E7%A7%9F%E6%88%B7%25/space/space%2Fold" {
		t.Fatalf("unexpected scope key: %q", got)
	}
}

func TestRelayPublishesStandaloneScope(t *testing.T) {
	event := eventbusbiz.Event{EventID: "event-1", TenantID: "tenant", ScopeKind: "sample", ScopeID: "item-1",
		Type: "sample.created", SchemaVersion: 1, Sequence: 1, OccurredAt: time.Unix(1, 0)}
	queue := &relayTestQueue{lease: &eventbusbiz.Lease{Event: event, Token: "first", Attempt: 1}}
	var received eventbusbiz.Event
	worked, err := relayNext(t.Context(), queue, relayTestPublisher(func(_ context.Context, got eventbusbiz.Event) error {
		received = got
		return nil
	}))
	if err != nil || !worked || received != event || queue.completed != 1 || queue.blocked != 0 {
		t.Fatalf("standalone relay: worked=%t err=%v event=%+v queue=%+v", worked, err, received, queue)
	}
}

func TestRelayRetriesBrokerFailureAndUncertainSettlement(t *testing.T) {
	event := eventbusbiz.Event{EventID: "event-1", TenantID: "tenant", ScopeKind: eventbusbiz.ProjectScope, ScopeID: "project",
		Type: "work_item.created", SchemaVersion: 1, Sequence: 1, OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	queue := &relayTestQueue{lease: &eventbusbiz.Lease{Event: event, Token: "first", Attempt: 1}}
	brokerErr := errors.New("broker unavailable")
	settlementErr := errors.New("settlement interrupted")
	var received []eventbusbiz.Event
	var sendErr = brokerErr
	publish := relayTestPublisher(func(ctx context.Context, event eventbusbiz.Event) error {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > eventbusbiz.PublishTimeout {
			t.Fatal("relay publish has no bounded deadline")
		}
		received = append(received, event)
		return sendErr
	})
	attempt := func(wantErr error) {
		t.Helper()
		worked, err := relayNext(t.Context(), queue, publish)
		if !worked || !errors.Is(err, wantErr) {
			t.Fatalf("relay attempt = %t, %v; want true, %v", worked, err, wantErr)
		}
	}
	attempt(brokerErr)
	if queue.completed != 0 || queue.retried != 1 {
		t.Fatalf("unacknowledged publish completed or did not retry: %#v", queue)
	}
	queue.lease.Token, queue.lease.Attempt = "second", 2
	queue.completeErr, sendErr = settlementErr, nil
	attempt(settlementErr)
	queue.lease.Token, queue.lease.Attempt = "third", 3
	queue.completeErr = nil
	attempt(nil)
	if queue.completed != 2 || queue.retried != 1 || !reflect.DeepEqual(received, []eventbusbiz.Event{event, event, event}) {
		t.Fatalf("relay altered identity or mishandled settlement: %#v, %#v", queue, received)
	}
}

func TestLogRelayFailureRedactsJoinedCause(t *testing.T) {
	logtest.PreserveDefault(t)
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	cause := errors.Join(errors.New("hidden-broker-message"), context.DeadlineExceeded,
		&pgconn.PgError{Code: "40001", Message: "hidden-retry-message"})
	logRelayFailure(t.Context(), relayFailure{stage: "schedule_retry", cause: cause})
	if !strings.Contains(output.String(), `"error_type":"*errors.joinError"`) ||
		!strings.Contains(output.String(), `"error_class":"timeout"`) ||
		!strings.Contains(output.String(), `"sqlstate":"40001"`) || strings.Contains(output.String(), "hidden-") {
		t.Fatalf("unexpected relay failure log: %s", &output)
	}
}

func TestRelayEmitsWorkerSpansAndRetryMetrics(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevMP := otel.GetMeterProvider()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
	})

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)

	event := eventbusbiz.Event{
		EventID: "event-otel-1", TenantID: "tenant", ScopeKind: eventbusbiz.ProjectScope, ScopeID: "project",
		Type: "work_item.created", SchemaVersion: 1, Sequence: 1,
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond),
	}
	const originTraceID = "00000000000000000000000000000005"
	const originSpanID = "000000000000000a"
	queue := &relayTestQueue{lease: &eventbusbiz.Lease{
		Event: event, Token: "tok-1", Attempt: 1,
		TraceParent: "00-" + originTraceID + "-" + originSpanID + "-01",
		TraceState:  "example=value",
	}}
	publishErr := errors.New("broker down")
	var failNext bool
	failNext = true
	publish := relayTestPublisher(func(ctx context.Context, _ eventbusbiz.Event) error {
		origin := trace.SpanContextFromContext(ctx)
		if !origin.IsRemote() || origin.TraceID().String() != originTraceID || origin.SpanID().String() != originSpanID ||
			origin.TraceState().Get("example") != "value" {
			t.Fatalf("publisher did not receive the durably recorded trace context: %+v", origin)
		}
		if failNext {
			return publishErr
		}
		return nil
	})

	if worked, err := relayNext(t.Context(), queue, publish); !worked || !errors.Is(err, publishErr) {
		t.Fatalf("expected publish error on first attempt, got worked=%t err=%v", worked, err)
	}
	failNext = false
	if worked, err := relayNext(t.Context(), queue, publish); !worked || err != nil {
		t.Fatalf("expected success on second attempt, got worked=%t err=%v", worked, err)
	}

	if len(recorder.Ended()) != 2 {
		t.Fatalf("expected 2 relay spans, got %d", len(recorder.Ended()))
	}
	for _, span := range recorder.Ended() {
		links := span.Links()
		if len(links) != 1 || links[0].SpanContext.TraceID().String() != originTraceID {
			t.Fatalf("attempt is missing a link to the source transaction: %+v", links)
		}
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	var sawRuns, sawDuration, sawRetries bool
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "ones.worker.runs":
				sawRuns = true
			case "ones.worker.execution.duration":
				sawDuration = true
			case "ones.worker.retries":
				sum := m.Data.(metricdata.Sum[int64])
				for _, dp := range sum.DataPoints {
					if dp.Value >= 1 {
						sawRetries = true
					}
				}
			}
		}
	}
	if !sawRuns || !sawDuration || !sawRetries {
		t.Fatalf("missing expected relay worker metrics: runs=%t duration=%t retries=%t", sawRuns, sawDuration, sawRetries)
	}
}
