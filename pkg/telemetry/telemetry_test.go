package telemetry

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestLowCardinalityMetricAttributeEnforcement(t *testing.T) {
	forbidden := []attribute.KeyValue{
		attribute.String(AttrBacklogDatabase, "postgres://user:pass@db/ones"),
		attribute.String(AttrBacklogDatabase, "tenant.123"),
		attribute.String(AttrBacklogDatabase, "0195c1e2-1111-7222-8333-444455556666"),
		attribute.Int(AttrBacklogDatabase, 123),
		attribute.String("tenant_id", "t1"),
		attribute.String("member_id", "m1"),
		attribute.String("record_id", "r1"),
		attribute.String("project_id", "p1"),
		attribute.String("user_id", "u1"),
		attribute.String("space_id", "s1"),
		attribute.String("request_id", "req1"),
		attribute.String("trace_id", "abc"),
		attribute.String("span_id", "def"),
		attribute.String("event_id", "evt1"),
		attribute.String("custom_id", "c1"),
		attribute.String("entity.id", "e1"),
		attribute.String("url.full", "https://example.com/a?b=c"),
		attribute.String("url.path", "/open/v1/projects/123"),
		attribute.String("http.target", "/open/v1/projects/123"),
		attribute.String("db.statement", "SELECT 1"),
		attribute.String("route", "/open/v1/projects/p1/records/0195c1e2-1111-7222-8333-444455556666"),
		attribute.String("route", "/open/v1/projects/12345/records"),
		attribute.String("route", "/open/v1/projects/{projectId}?cursor=secret"),
		attribute.String("worker", "job-0195c1e2-1111-7222-8333-444455556666"),
	}
	for _, kv := range forbidden {
		err := ValidateMetricAttributes(kv)
		if !errors.Is(err, ErrHighCardinalityAttribute) {
			t.Errorf("ValidateMetricAttributes(%s=%v) = %v, want ErrHighCardinalityAttribute", kv.Key, kv.Value.AsInterface(), err)
		}
	}

	allowed := []attribute.KeyValue{
		attribute.String(AttrBacklogDatabase, "shared"),
		attribute.String(AttrRoute, "/open/v1/projects/{projectId}/records/{recordId}"),
		attribute.String(AttrRoute, "unmatched"),
		attribute.String(AttrMethod, "GET"),
		attribute.String(AttrStatusClass, "2xx"),
		attribute.String(AttrErrorCode, "record_not_found"),
		attribute.String(AttrPool, "primary"),
		attribute.String(AttrState, "in_use"),
		attribute.String(AttrQueue, "relay"),
		attribute.String(AttrWorker, "automation.event"),
		attribute.String(AttrOutcome, "ok"),
	}
	if err := ValidateMetricAttributes(allowed...); err != nil {
		t.Fatalf("ValidateMetricAttributes rejected valid low-cardinality attributes: %v", err)
	}

	mixed := append([]attribute.KeyValue{
		attribute.String("tenant_id", "t1"),
		attribute.String("project_id", "p1"),
		attribute.String("record_id", "r1"),
		attribute.String("member_id", "m1"),
	}, allowed...)
	sanitized := SanitizeMetricAttributes(mixed...)
	if len(sanitized) != len(allowed) {
		t.Fatalf("SanitizeMetricAttributes kept %d attributes, want %d: %+v", len(sanitized), len(allowed), sanitized)
	}
	if err := ValidateMetricAttributes(sanitized...); err != nil {
		t.Fatalf("sanitized attributes still failed validation: %v", err)
	}

	for raw, want := range map[string]string{
		"":                                    "unmatched",
		"unmatched":                           "unmatched",
		"/healthz":                            "/healthz",
		"/open/v1/projects/{projectId}/views": "/open/v1/projects/{projectId}/views",
		"/open/v1/projects/12345/views":       "unmatched",
		"/open/v1/projects/a/records/0195c1e2-1111-7222-8333-444455556666": "unmatched",
		"/open/v1/projects/{projectId}?q=hide":                             "unmatched",
		"relative/path":                                                    "unmatched",
	} {
		if got := SanitizeRouteTemplate(raw); got != want {
			t.Errorf("SanitizeRouteTemplate(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSafeNoopDowngradeWhenDisabledOrUnconfigured(t *testing.T) {
	ctx := t.Context()

	// Disabled config produces noop provider.
	disabled, err := Init(ctx, DefaultConfig(), WithSetGlobal(false))
	if err != nil {
		t.Fatalf("Init(disabled) failed: %v", err)
	}
	if disabled.Enabled() || disabled.TracesEnabled() || disabled.MetricsEnabled() {
		t.Fatalf("disabled provider unexpectedly enabled: traces=%t metrics=%t", disabled.TracesEnabled(), disabled.MetricsEnabled())
	}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	spanCtx, span := disabled.HTTP().StartServerSpan(ctx, req, "req-noop")
	if attrs := TraceLogAttrs(spanCtx); len(attrs) != 0 {
		t.Fatalf("expected no trace log attrs in noop mode, got %+v", attrs)
	}
	disabled.HTTP().FinishServerSpan(span, "/healthz", http.MethodGet, http.StatusOK, "")
	disabled.HTTP().RecordRequest(spanCtx, "/healthz", http.MethodGet, http.StatusOK, "", 5*time.Millisecond)
	if err := disabled.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(disabled) failed: %v", err)
	}
	if err := disabled.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown(disabled) failed: %v", err)
	}

	// Enabled without any OTLP endpoint cleanly downgrades to noop without network calls.
	unconfigured, err := Init(ctx, Config{Enabled: true, ServiceName: "ones", SampleRatio: 1.0}, WithSetGlobal(false))
	if err != nil {
		t.Fatalf("Init(enabled without endpoint) failed: %v", err)
	}
	if unconfigured.Enabled() || unconfigured.TracesEnabled() || unconfigured.MetricsEnabled() {
		t.Fatalf("provider without endpoints should downgrade to noop: traces=%t metrics=%t", unconfigured.TracesEnabled(), unconfigured.MetricsEnabled())
	}
	if err := unconfigured.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(unconfigured) failed: %v", err)
	}

	// Nil provider is safe for Shutdown and accessors.
	var nilProvider *Provider
	if nilProvider.Enabled() || nilProvider.Shutdown(ctx) != nil {
		t.Fatal("nil Provider was not safely handled")
	}
}

func TestHTTPTracingW3CPropagationAndMetrics(t *testing.T) {
	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	recorder := tracetest.NewSpanRecorder()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServiceName = "ones-test"
	cfg.ServiceRole = "serve"
	provider, err := Init(ctx, cfg,
		WithMetricReader(reader),
		WithSpanProcessor(recorder),
		WithSetGlobal(false),
	)
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer func() {
		if err := provider.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown failed: %v", err)
		}
	}()
	if !provider.Enabled() || !provider.TracesEnabled() || !provider.MetricsEnabled() {
		t.Fatalf("expected active SDK provider, got traces=%t metrics=%t", provider.TracesEnabled(), provider.MetricsEnabled())
	}

	// A valid incoming W3C trace is linked to the server-owned root.
	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingParentSpanID = "00f067aa0ba902b7"
	req := httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/records/r1", nil)
	req.Header.Set("Traceparent", "00-"+incomingTraceID+"-"+incomingParentSpanID+"-01")

	spanCtx, span := provider.HTTP().StartServerSpan(ctx, req, "0123456789abcdef0123456789abcdef")
	localTraceID := span.SpanContext().TraceID().String()
	logAttrs := TraceLogAttrs(spanCtx)
	if len(logAttrs) != 2 || logAttrs[0].Key != "trace_id" || logAttrs[0].Value.String() != localTraceID || localTraceID == incomingTraceID ||
		logAttrs[1].Key != "span_id" || logAttrs[1].Value.String() == "" || logAttrs[1].Value.String() == incomingParentSpanID {
		t.Fatalf("unexpected TraceLogAttrs: %+v", logAttrs)
	}
	provider.HTTP().FinishServerSpan(span, "/open/v1/projects/{projectId}/records/{recordId}", http.MethodGet, http.StatusInternalServerError, "internal")
	provider.HTTP().RecordRequest(spanCtx, "/open/v1/projects/{projectId}/records/{recordId}", http.MethodGet, http.StatusInternalServerError, "internal", 42*time.Millisecond)
	provider.HTTP().RecordRequest(ctx, "/open/v1/projects/raw-123/records/0195c1e2-1111-7222-8333-444455556666", "PURGE", http.StatusOK, "", 5*time.Millisecond)

	// Verify recorded span.
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(spans))
	}
	gotSpan := spans[0]
	if gotSpan.Name() != "GET /open/v1/projects/{projectId}/records/{recordId}" {
		t.Fatalf("span name = %q", gotSpan.Name())
	}
	links := gotSpan.Links()
	if gotSpan.Parent().IsValid() || len(links) != 1 || links[0].SpanContext.TraceID().String() != incomingTraceID ||
		links[0].SpanContext.SpanID().String() != incomingParentSpanID {
		t.Fatalf("incoming W3C trace was not linked to a local root: parent=%v links=%v", gotSpan.Parent(), links)
	}
	if gotSpan.SpanKind() != trace.SpanKindServer || gotSpan.Status().Code != codes.Error {
		t.Fatalf("unexpected span kind/status: kind=%v status=%+v", gotSpan.SpanKind(), gotSpan.Status())
	}

	// Verify W3C round-trip inject/extract on propagator.
	carrier := propagation.MapCarrier{}
	provider.Propagator().Inject(spanCtx, carrier)
	propagated := provider.Propagator().Extract(ctx, carrier)
	if trace.SpanContextFromContext(propagated).TraceID().String() != localTraceID {
		t.Fatalf("propagator did not inject traceparent: %+v", carrier)
	}

	// Collect metrics and assert low-cardinality compliance across every data point.
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	assertAllMetricAttributesLowCardinality(t, rm)

	metricsByName := indexMetrics(rm)
	for _, name := range []string{"ones.http.server.requests", "ones.http.server.errors", "ones.http.server.duration"} {
		if _, ok := metricsByName[name]; !ok {
			t.Errorf("missing expected HTTP metric %q", name)
		}
	}
	reqSum := metricsByName["ones.http.server.requests"].Data.(metricdata.Sum[int64])
	if len(reqSum.DataPoints) != 2 {
		t.Fatalf("expected 2 request data points, got %d", len(reqSum.DataPoints))
	}
	var sawSanitizedUnmatched bool
	for _, dp := range reqSum.DataPoints {
		routeVal, _ := dp.Attributes.Value(AttrRoute)
		methodVal, _ := dp.Attributes.Value(AttrMethod)
		if routeVal.AsString() == "unmatched" && methodVal.AsString() == "OTHER" {
			sawSanitizedUnmatched = true
		}
	}
	if !sawSanitizedUnmatched {
		t.Fatal("raw UUID path / unknown method were not normalized to route=unmatched, method=OTHER")
	}
}

func TestBacklogResourcesAndAggregation(t *testing.T) {
	ctx := t.Context()
	instances := map[string]bool{}
	type key struct{ env, queue, outcome, slot string }
	type source struct {
		key
		database string
	}
	counts := map[source]int64{}
	ages := map[source]float64{}
	for _, replica := range []struct {
		env, db, job, role string
		count              int64
		age                float64
	}{
		{"prod", "shared", "ones", "run-workflow-jobs", 5, 80},
		{"prod", "shared", "ones-project", "project.worker", 4, 90},
		{"prod", "shared", "ones-project", "project", 3, 30},
		{"prod", "separate", "ones-project", "project.worker", 2, 55},
		{"test", "shared", "ones", "run-workflow-jobs", 10, 120},
	} {
		reader := sdkmetric.NewManualReader()
		cfg := Config{Enabled: true, ServiceName: replica.job, ServiceRole: replica.role, BacklogDatabase: replica.db}
		provider, err := Init(ctx, cfg, WithMetricReader(reader), WithSetGlobal(false))
		if err != nil {
			t.Fatal(err)
		}
		_, err = provider.RegisterEventBacklogObserver(func(context.Context) (EventBacklogSnapshot, error) {
			return EventBacklogSnapshot{Relay: QueueBacklog{Count: replica.count, OldestAgeSeconds: replica.age}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		err = provider.RegisterWorkerBacklogObserver([]string{"workflow_upgrade"}, func(context.Context) ([]WorkerBacklogSample, error) {
			return []WorkerBacklogSample{
				{Queue: "workflow_upgrade", State: "queued", Count: replica.count + 1, OldestDueAgeSeconds: replica.age},
				{Queue: "workflow_upgrade", State: "queued", TenantSlot: 1, Count: replica.count, OldestDueAgeSeconds: replica.age},
				{Queue: "workflow_upgrade", State: "running", TenantSlot: 1, Count: 1},
				{Queue: "workflow_upgrade", State: "queued", TenantSlot: -1, Count: 1, OldestDueAgeSeconds: 8},
			}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(ctx, &rm); err != nil {
			t.Fatal(err)
		}
		if err := provider.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		assertAllMetricAttributesLowCardinality(t, rm)
		res := rm.Resource.Set()
		name, _ := res.Value("service.name")
		id, _ := res.Value("service.instance.id")
		role, _ := res.Value("ones.role")
		job, instance := name.AsString(), id.AsString()
		if job != replica.job || role.AsString() != replica.role || uuid.Validate(instance) != nil || instances[instance] {
			t.Fatalf("invalid or reused resource %v", res)
		}
		instances[instance] = true
		// The collector supplies env. All other grouping keys must come from the gauges.
		group := func(attrs attribute.Set) source {
			value := func(k attribute.Key) string { v, _ := attrs.Value(k); return v.AsString() }
			db := value(AttrBacklogDatabase)
			if db != replica.db {
				t.Fatalf("database = %q, want %q", db, replica.db)
			}
			return source{key{replica.env, value(AttrQueue), value(AttrOutcome), value("tenant_slot")}, db}
		}
		for _, m := range indexMetrics(rm) {
			switch gauge := m.Data.(type) {
			case metricdata.Gauge[int64]:
				for _, point := range gauge.DataPoints {
					k := group(point.Attributes)
					counts[k] = max(counts[k], point.Value)
				}
			case metricdata.Gauge[float64]:
				for _, point := range gauge.DataPoints {
					k := group(point.Attributes)
					ages[k] = max(ages[k], point.Value)
				}
			}
		}
	}
	total := map[key]int64{}
	oldest := map[key]float64{}
	for k, count := range counts {
		total[k.key] += count
	}
	for k, age := range ages {
		oldest[k.key] = max(oldest[k.key], age)
	}
	for _, tc := range []struct {
		env              string
		count, databases int64
		age              float64
	}{{"prod", 7, 2, 90}, {"test", 10, 1, 120}} {
		if total[key{tc.env, "relay", "", ""}] != tc.count || oldest[key{tc.env, "relay", "", ""}] != tc.age ||
			total[key{tc.env, "workflow_upgrade", "queued", ""}] != tc.count+tc.databases ||
			oldest[key{tc.env, "workflow_upgrade", "", ""}] != tc.age ||
			total[key{tc.env, "workflow_upgrade", "queued", "1"}] != tc.count ||
			total[key{tc.env, "workflow_upgrade", "running", "1"}] != tc.databases ||
			total[key{tc.env, "workflow_upgrade", "queued", "other"}] != tc.databases ||
			oldest[key{tc.env, "workflow_upgrade", "", "1"}] != tc.age ||
			oldest[key{tc.env, "workflow_upgrade", "", "other"}] != 8 {
			t.Fatalf("wrong %s backlog: counts=%v ages=%v", tc.env, total, oldest)
		}
	}
}

func TestBacklogQueueAttributes(t *testing.T) {
	probe := func(context.Context) ([]WorkerBacklogSample, error) { return nil, nil }
	for _, names := range [][]string{{""}, {"record_import", "record_import"}, {"queue?private"}, {"0195c1e2-1111-7222-8333-444455556666"}} {
		if err := new(Provider).RegisterWorkerBacklogObserver(names, probe); err == nil {
			t.Errorf("invalid queue selection accepted: %v", names)
		}
	}
}

func TestWorkerBacklogTenantSlots(t *testing.T) {
	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	cfg := DefaultConfig()
	cfg.Enabled = true
	provider, err := Init(ctx, cfg, WithMetricReader(reader), WithSetGlobal(false))
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown(ctx)
	queues := []string{"record_import"}
	if err := provider.RegisterWorkerBacklogObserver(queues, func(context.Context) ([]WorkerBacklogSample, error) {
		return []WorkerBacklogSample{
			{Queue: "record_import", State: "queued", Count: 3, OldestDueAgeSeconds: 90},
			{Queue: "record_import", State: "private_value", Count: 999},
			{Queue: "file_verify", State: "queued", Count: 999},
			{Queue: "file_verify", State: "queued", TenantSlot: 1, Count: 999},
			{Queue: "record_import", State: "queued", TenantSlot: 1, Count: 1, OldestDueAgeSeconds: 45},
			{Queue: "record_import", State: "queued", TenantSlot: 2},
			{Queue: "record_import", State: "queued", TenantSlot: -1, Count: 2, OldestDueAgeSeconds: 90},
			{Queue: "record_import", State: "queued", TenantSlot: 17, Count: 999},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	queues[0] = "file_verify"
	var data metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &data); err != nil {
		t.Fatal(err)
	}
	assertAllMetricAttributesLowCardinality(t, data)
	metrics := indexMetrics(data)
	counts := metrics["ones.worker.backlog.count"].Data.(metricdata.Gauge[int64]).DataPoints
	ages := metrics["ones.worker.backlog.oldest_due_age_seconds"].Data.(metricdata.Gauge[float64]).DataPoints
	if len(counts) != 1 || counts[0].Value != 3 || counts[0].Attributes.HasValue("tenant_slot") ||
		len(ages) != 1 || ages[0].Value != 90 || ages[0].Attributes.HasValue("tenant_slot") {
		t.Fatal("unexpected aggregate worker series")
	}
	bySlot := map[string]int64{}
	ageBySlot := map[string]float64{}
	for _, point := range metrics["ones.worker.tenant.backlog.count"].Data.(metricdata.Gauge[int64]).DataPoints {
		slot, _ := point.Attributes.Value("tenant_slot")
		bySlot[slot.AsString()] = point.Value
	}
	for _, point := range metrics["ones.worker.tenant.backlog.oldest_due_age_seconds"].Data.(metricdata.Gauge[float64]).DataPoints {
		slot, _ := point.Attributes.Value("tenant_slot")
		ageBySlot[slot.AsString()] = point.Value
	}
	if !maps.Equal(bySlot, map[string]int64{"1": 1, "2": 0, "other": 2}) ||
		!maps.Equal(ageBySlot, map[string]float64{"1": 45, "2": 0, "other": 90}) {
		t.Fatalf("unexpected worker slot series: %v %v", bySlot, ageBySlot)
	}
}

func TestDBStatsEventBacklogAndWorkerMetrics(t *testing.T) {
	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	recorder := tracetest.NewSpanRecorder()

	cfg := DefaultConfig()
	cfg.Enabled = true
	provider, err := Init(ctx, cfg,
		WithMetricReader(reader),
		WithSpanProcessor(recorder),
		WithSetGlobal(false),
	)
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer func() {
		if err := provider.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown failed: %v", err)
		}
	}()

	conn := openStubSQLDB(t)
	conn.SetMaxOpenConns(12)
	if _, err := provider.RegisterDBStats(conn, "primary"); err != nil {
		t.Fatalf("RegisterDBStats failed: %v", err)
	}

	probeErr := false
	if _, err := provider.RegisterEventBacklogObserver(func(context.Context) (EventBacklogSnapshot, error) {
		if probeErr {
			return EventBacklogSnapshot{}, errors.New("transient db timeout")
		}
		return EventBacklogSnapshot{
			Relay:           QueueBacklog{Count: 3, OldestAgeSeconds: 4.25},
			InboxQuarantine: QueueBacklog{Count: 7, OldestAgeSeconds: 12.5},
		}, nil
	}); err != nil {
		t.Fatalf("RegisterEventBacklogObserver failed: %v", err)
	}

	if err := provider.RegisterWorkerBacklogObserver([]string{"automation_event", "webhook_delivery"}, func(context.Context) ([]WorkerBacklogSample, error) {
		return []WorkerBacklogSample{
			{Queue: "automation_event", State: "dead_letter", Count: 2},
			{Queue: "webhook_delivery", State: "circuit_open", Count: 1},
			{Queue: "unregistered_queue", State: "circuit_open", Count: 400},
		}, nil
	}); err != nil {
		t.Fatalf("RegisterWorkerBacklogObserver failed: %v", err)
	}

	wCtx, wSpan := provider.Workers().StartSpan(ctx, "automation.event")
	provider.Workers().RecordRun(wCtx, "automation.event", 35*time.Millisecond, "ok")
	provider.Workers().RecordRetry(wCtx, "event_message_relay", "publish")
	provider.Workers().FinishSpan(wSpan, "ok", nil)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	assertAllMetricAttributesLowCardinality(t, rm)

	metricsByName := indexMetrics(rm)
	for _, name := range []string{
		"ones.db.pool.connections",
		"ones.db.pool.max_open",
		"ones.db.pool.wait_count",
		"ones.db.pool.wait_duration_ms",
		"ones.event.backlog.count",
		"ones.event.backlog.oldest_age_seconds",
		"ones.worker.execution.duration",
		"ones.worker.runs",
		"ones.worker.retries",
		"ones.worker.backlog.count",
	} {
		if _, ok := metricsByName[name]; !ok {
			t.Errorf("missing expected metric %q", name)
		}
	}

	workerBacklog := metricsByName["ones.worker.backlog.count"].Data.(metricdata.Gauge[int64])
	if len(workerBacklog.DataPoints) != 2 {
		t.Fatalf("worker backlog emitted an unexpected series: %+v", workerBacklog.DataPoints)
	}
	maxOpenGauge := metricsByName["ones.db.pool.max_open"].Data.(metricdata.Gauge[int64])
	if len(maxOpenGauge.DataPoints) != 1 || maxOpenGauge.DataPoints[0].Value != 12 {
		t.Fatalf("unexpected max_open gauge: %+v", maxOpenGauge.DataPoints)
	}
	backlogCounts := metricsByName["ones.event.backlog.count"].Data.(metricdata.Gauge[int64])
	countsByQueue := map[string]int64{}
	for _, dp := range backlogCounts.DataPoints {
		if db, _ := dp.Attributes.Value(AttrBacklogDatabase); db.AsString() != "shared" {
			t.Fatalf("unexpected default database on event count: %v", dp.Attributes.ToSlice())
		}
		q, _ := dp.Attributes.Value(AttrQueue)
		countsByQueue[q.AsString()] = dp.Value
	}
	agesByQueue := map[string]float64{}
	for _, dp := range metricsByName["ones.event.backlog.oldest_age_seconds"].Data.(metricdata.Gauge[float64]).DataPoints {
		if db, _ := dp.Attributes.Value(AttrBacklogDatabase); db.AsString() != "shared" {
			t.Fatalf("unexpected default database on event age: %v", dp.Attributes.ToSlice())
		}
		q, _ := dp.Attributes.Value(AttrQueue)
		agesByQueue[q.AsString()] = dp.Value
	}
	if !maps.Equal(countsByQueue, map[string]int64{"relay": 3, "inbox_quarantine": 7}) ||
		!maps.Equal(agesByQueue, map[string]float64{"relay": 4.25, "inbox_quarantine": 12.5}) {
		t.Fatalf("unexpected event backlog counts=%v ages=%v", countsByQueue, agesByQueue)
	}

	// Probe errors must not fail metric collection.
	probeErr = true
	var rm2 metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm2); err != nil {
		t.Fatalf("Collect should survive transient probe error, got: %v", err)
	}
}

func TestParseOTLPEndpointAndHeaders(t *testing.T) {
	ep, err := parseOTLPEndpoint("http://127.0.0.1:4318", false, defaultTracesURLPath)
	if err != nil || ep.host != "127.0.0.1:4318" || ep.urlPath != "/v1/traces" || !ep.insecure {
		t.Fatalf("unexpected http endpoint parse: %+v, %v", ep, err)
	}
	ep, err = parseOTLPEndpoint("https://otel.example:4318/custom/metrics", false, defaultMetricsURLPath)
	if err != nil || ep.host != "otel.example:4318" || ep.urlPath != "/custom/metrics" || ep.insecure {
		t.Fatalf("unexpected https endpoint parse: %+v, %v", ep, err)
	}
	ep, err = parseOTLPEndpoint("collector:4318", true, defaultTracesURLPath)
	if err != nil || ep.host != "collector:4318" || ep.urlPath != "/v1/traces" || !ep.insecure {
		t.Fatalf("unexpected host:port endpoint parse: %+v, %v", ep, err)
	}
	if _, err := parseOTLPEndpoint("ftp://collector:4318", false, defaultTracesURLPath); err == nil {
		t.Fatal("expected unsupported scheme error")
	}
	headers, err := parseOTLPHeaders("x-a=1, x-b = two ")
	if err != nil || headers["x-a"] != "1" || headers["x-b"] != "two" {
		t.Fatalf("unexpected headers parse: %+v, %v", headers, err)
	}
	if _, err := parseOTLPHeaders("malformed"); err == nil {
		t.Fatal("expected malformed header error")
	}
}

func indexMetrics(rm metricdata.ResourceMetrics) map[string]metricdata.Metrics {
	out := make(map[string]metricdata.Metrics)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m
		}
	}
	return out
}

func assertAllMetricAttributesLowCardinality(t *testing.T, rm metricdata.ResourceMetrics) {
	t.Helper()
	// A resource attribute such as service.name must not become a gauge
	// dimension, even when it passes the general cardinality check.
	backlogKeys := map[string][]string{
		"ones.event.backlog.count":                          {AttrBacklogDatabase, AttrQueue},
		"ones.event.backlog.oldest_age_seconds":             {AttrBacklogDatabase, AttrQueue},
		"ones.worker.backlog.count":                         {AttrBacklogDatabase, AttrQueue, AttrOutcome},
		"ones.worker.backlog.oldest_due_age_seconds":        {AttrBacklogDatabase, AttrQueue},
		"ones.worker.tenant.backlog.count":                  {AttrBacklogDatabase, AttrQueue, AttrOutcome, "tenant_slot"},
		"ones.worker.tenant.backlog.oldest_due_age_seconds": {AttrBacklogDatabase, AttrQueue, "tenant_slot"},
	}
	checkSet := func(metricName string, set attribute.Set) {
		if err := ValidateMetricAttributes(set.ToSlice()...); err != nil {
			t.Errorf("metric %q emitted forbidden high-cardinality attributes %v: %v", metricName, set.ToSlice(), err)
		}
		keys := backlogKeys[metricName]
		for _, key := range keys {
			if len(keys) != set.Len() || !set.HasValue(attribute.Key(key)) {
				t.Errorf("metric %q emitted %v, want only %v", metricName, set.ToSlice(), keys)
				break
			}
		}
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					checkSet(m.Name, dp.Attributes)
				}
			case metricdata.Sum[float64]:
				for _, dp := range data.DataPoints {
					checkSet(m.Name, dp.Attributes)
				}
			case metricdata.Gauge[int64]:
				for _, dp := range data.DataPoints {
					checkSet(m.Name, dp.Attributes)
				}
			case metricdata.Gauge[float64]:
				for _, dp := range data.DataPoints {
					checkSet(m.Name, dp.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					checkSet(m.Name, dp.Attributes)
				}
			case metricdata.Histogram[int64]:
				for _, dp := range data.DataPoints {
					checkSet(m.Name, dp.Attributes)
				}
			}
		}
	}
}

var registerStubDriverOnce sync.Once

type stubSQLDriver struct{}

type stubSQLConn struct{}

func (stubSQLDriver) Open(string) (driver.Conn, error) { return stubSQLConn{}, nil }

func (stubSQLConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (stubSQLConn) Close() error { return nil }

func (stubSQLConn) Begin() (driver.Tx, error) { return nil, errors.New("not implemented") }

func openStubSQLDB(t *testing.T) *sql.DB {
	t.Helper()
	registerStubDriverOnce.Do(func() {
		sql.Register("ones_telemetry_stub", stubSQLDriver{})
	})
	conn, err := sql.Open("ones_telemetry_stub", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
