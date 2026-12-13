package kafkaevents

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

func TestProjectKafkaRecord(t *testing.T) {
	source := eventbusbiz.BrokerSource{ClusterID: "test-cluster", TopicID: "d268e0ac-14ae-454e-b65e-8dcd5b934040",
		Topic: "ones-events", GroupID: "ones-test-group"}
	event := eventbusbiz.Event{EventID: "event-1", TenantID: "tenant", ScopeKind: eventbusbiz.ProjectScope,
		ScopeID: "project", Type: "work_item.node_completed", SchemaVersion: 1,
		Sequence: 9, OccurredAt: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	wrongDecode := append(append([]byte(nil), payload...), []byte(" null")...)
	unknownPayload := append(append([]byte(nil), payload[:len(payload)-1]...), []byte(`,"data":{"field":"private"}}`)...)
	retry := errors.New("temporary projection error")
	for _, test := range []struct {
		name            string
		key             string
		payload         []byte
		inputQuarantine string
		appliedReason   string
		applyErr        error
	}{
		{name: "valid metadata", key: event.Key(), payload: payload},
		{name: "incorrect partition key", key: "other", payload: payload, inputQuarantine: "invalid_key", appliedReason: "invalid_key"},
		{name: "trailing JSON", key: event.Key(), payload: wrongDecode, inputQuarantine: "invalid_envelope", appliedReason: "invalid_envelope"},
		{name: "unknown data field", key: event.Key(), payload: unknownPayload, inputQuarantine: "invalid_envelope", appliedReason: "invalid_envelope"},
		{name: "stored identity conflict", key: event.Key(), payload: payload, appliedReason: "identity_conflict"},
		{name: "outside authoritative history", key: event.Key(), payload: payload, appliedReason: "outside_history"},
		{name: "atomic quarantine failed", key: "other", payload: payload, inputQuarantine: "invalid_key", applyErr: retry},
		{name: "atomic projection failed", key: event.Key(), payload: payload, applyErr: retry},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := &kgo.Record{Topic: source.Topic, Partition: 2, Offset: 7, Key: []byte(test.key), Value: test.payload}
			want := eventbusbiz.BrokerRecord{Source: source, Partition: record.Partition, Offset: record.Offset, QuarantineReason: test.inputQuarantine}
			if test.inputQuarantine == "" {
				want.Event = event
			}
			writes := 0
			projector := testProjector{
				apply: func(received eventbusbiz.BrokerRecord) (string, error) {
					writes++
					if received != want {
						t.Fatalf("atomic broker record %+v, want %+v", received, want)
					}
					return test.appliedReason, test.applyErr
				},
			}
			if err := projectRecord(t.Context(), projector, source, record); !errors.Is(err, test.applyErr) {
				t.Fatalf("project record returned %v, want %v", err, test.applyErr)
			}
			if writes != 1 {
				t.Fatalf("record was passed to the atomic Store boundary %d times", writes)
			}
		})
	}
}

type testProjector struct {
	apply func(eventbusbiz.BrokerRecord) (string, error)
}

func (testProjector) CheckBrokerOffsets(context.Context, eventbusbiz.BrokerSource, map[int32]int64) error {
	return errors.New("single-record projection unexpectedly checked the broker offsets")
}

func (projector testProjector) ApplyBrokerRecord(_ context.Context, record eventbusbiz.BrokerRecord) (string, error) {
	return projector.apply(record)
}

type contextCapturingProjector struct {
	seenSpanContext trace.SpanContext
}

func (contextCapturingProjector) CheckBrokerOffsets(context.Context, eventbusbiz.BrokerSource, map[int32]int64) error {
	return nil
}

func (p *contextCapturingProjector) ApplyBrokerRecord(ctx context.Context, _ eventbusbiz.BrokerRecord) (string, error) {
	p.seenSpanContext = trace.SpanContextFromContext(ctx)
	return "", nil
}

func TestKafkaHeaderTraceContextPropagationAndMetrics(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevMP := otel.GetMeterProvider()
	prevProp := otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		otel.SetTextMapPropagator(prevProp)
	})

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	source := eventbusbiz.BrokerSource{
		ClusterID: "test-cluster",
		TopicID:   "d268e0ac-14ae-454e-b65e-8dcd5b934040",
		Topic:     "ones-events",
		GroupID:   "ones-test-group",
	}
	event := eventbusbiz.Event{
		EventID:       "event-trace-1",
		TenantID:      "tenant",
		ScopeKind:     eventbusbiz.ProjectScope,
		ScopeID:       "project",
		Type:          "work_item.created",
		SchemaVersion: 1,
		Sequence:      1,
		OccurredAt:    time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC),
	}

	producerCtx, producerSpan := tp.Tracer("test-producer").Start(t.Context(), "producer.send")
	record, err := buildRecord(producerCtx, source.Topic, event)
	producerSpan.End()
	if err != nil {
		t.Fatalf("buildRecord failed: %v", err)
	}
	if len(record.Headers) == 0 {
		t.Fatal("expected traceparent header to be injected into Kafka record")
	}

	projector := &contextCapturingProjector{}
	if err := projectRecord(t.Context(), projector, source, record); err != nil {
		t.Fatalf("projectRecord failed: %v", err)
	}
	if !projector.seenSpanContext.IsValid() {
		t.Fatal("ApplyBrokerRecord did not receive a valid span context")
	}
	if projector.seenSpanContext.TraceID() != producerSpan.SpanContext().TraceID() {
		t.Fatalf("trace ID did not propagate across Kafka headers: got %s, want %s",
			projector.seenSpanContext.TraceID(), producerSpan.SpanContext().TraceID())
	}

	var sawConsumerSpan bool
	for _, s := range recorder.Ended() {
		if s.Name() == "kafka.consume" &&
			s.SpanContext().TraceID() == producerSpan.SpanContext().TraceID() &&
			s.Parent().SpanID() == producerSpan.SpanContext().SpanID() {
			sawConsumerSpan = true
		}
	}
	if !sawConsumerSpan {
		t.Fatalf("consumer span did not link to producer span: %+v", recorder.Ended())
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	var sawRuns, sawDuration bool
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "ones.worker.runs":
				sawRuns = true
			case "ones.worker.execution.duration":
				sawDuration = true
			}
		}
	}
	if !sawRuns || !sawDuration {
		t.Fatalf("missing projection worker metrics: runs=%t duration=%t", sawRuns, sawDuration)
	}
}
