package telemetry

import (
	"net/http"
	"net/http/httptest"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHTTPServerSamplerIgnoresExternalTraceFlags(t *testing.T) {
	for _, tc := range []struct {
		name, externalFlag string
		sampler            sdktrace.Sampler
		recorded           bool
	}{
		{"cannot force sampling", "01", sdktrace.NeverSample(), false},
		{"cannot suppress sampling", "00", sdktrace.AlwaysSample(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.ParentBased(tc.sampler)), sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { _ = provider.Shutdown(t.Context()) })
			instruments := NewHTTPInstruments(nil, provider)
			request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			request.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-"+tc.externalFlag)
			_, span := instruments.StartServerSpan(request.Context(), request, "test")
			span.End()
			if span.SpanContext().IsSampled() != tc.recorded || (len(recorder.Ended()) == 1) != tc.recorded ||
				span.SpanContext().TraceID().String() == "4bf92f3577b34da6a3ce929d0e0e4736" {
				t.Fatalf("external TraceContext controlled local trace: %v", span.SpanContext())
			}
		})
	}
}
