package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
)

type stubReader struct {
	exportErr error
}

func (s *stubReader) QueryPanoramaMetrics(context.Context, metricsquery.Caller, string, metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricResult, error) {
	return metricsquery.PanoramaMetricResult{ViewRevision: metricsquery.PanoramaReadRevision(strings.Repeat("a", 64)), Buckets: []metricsquery.PanoramaMetricBucket{}}, nil
}

func (s *stubReader) DrilldownPanoramaMetrics(context.Context, metricsquery.Caller, string, metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	return metricsquery.PanoramaMetricDrilldownPage{Items: []metricsquery.PanoramaMetricDrilldownItem{}}, nil
}

func (s *stubReader) QueryPanoramaMetricChart(context.Context, metricsquery.Caller, string, string) (metricsquery.PanoramaMetricResult, error) {
	return metricsquery.PanoramaMetricResult{ViewRevision: metricsquery.PanoramaReadRevision(strings.Repeat("a", 64)), Buckets: []metricsquery.PanoramaMetricBucket{}}, nil
}

func (s *stubReader) DrilldownPanoramaMetricChart(context.Context, metricsquery.Caller, string, string, metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	return metricsquery.PanoramaMetricDrilldownPage{Items: []metricsquery.PanoramaMetricDrilldownItem{}}, nil
}

func (s *stubReader) QueryProjectViewMetricChart(context.Context, metricsquery.Caller, string, string, string) (metricsquery.ProjectViewMetricResult, error) {
	return metricsquery.ProjectViewMetricResult{ViewRevision: metricsquery.ProjectViewReadRevision(strings.Repeat("a", 64)), Buckets: []metricsquery.PanoramaMetricBucket{}}, nil
}

func (s *stubReader) DrilldownProjectViewMetricChart(context.Context, metricsquery.Caller, string, string, string, metricsquery.ProjectViewMetricDrilldownInput) (metricsquery.ProjectViewMetricDrilldownPage, error) {
	return metricsquery.ProjectViewMetricDrilldownPage{Items: []metricsquery.PanoramaMetricDrilldownItem{}}, nil
}

func (s *stubReader) QueryMetricBoardChart(context.Context, metricsquery.Caller, string, string) (metricsquery.MetricBoardChartResult, error) {
	return metricsquery.MetricBoardChartResult{Buckets: []metricsquery.PanoramaMetricBucket{}}, nil
}

func (s *stubReader) DrilldownMetricBoardChart(context.Context, metricsquery.Caller, string, string, metricsquery.MetricBoardChartDrilldownInput) (metricsquery.MetricBoardChartDrilldownPage, error) {
	return metricsquery.MetricBoardChartDrilldownPage{Items: []metricsquery.PanoramaMetricDrilldownItem{}}, nil
}

func (s *stubReader) RecordDetailMetricCharts(context.Context, metricsquery.Caller, string, string) ([]metricsquery.MetricChart, error) {
	return nil, nil
}

func (s *stubReader) QueryRecordDetailMetricChart(context.Context, metricsquery.Caller, string, string, string) (metricsquery.RecordDetailMetricChartResult, error) {
	return metricsquery.RecordDetailMetricChartResult{Buckets: []metricsquery.PanoramaMetricBucket{}}, nil
}

func (s *stubReader) DrilldownRecordDetailMetricChart(context.Context, metricsquery.Caller, string, string, string, metricsquery.RecordDetailMetricChartDrilldownInput) (metricsquery.RecordDetailMetricChartDrilldownPage, error) {
	return metricsquery.RecordDetailMetricChartDrilldownPage{Items: []metricsquery.PanoramaMetricDrilldownItem{}}, nil
}

func (s *stubReader) MetricChartSnapshotHistory(context.Context, metricsquery.Caller, metricsquery.MetricChartRef) ([]metricsquery.MetricChartSnapshot, error) {
	return nil, nil
}

func (s *stubReader) MetricChartSnapshot(context.Context, metricsquery.Caller, string) (metricsquery.MetricChartSnapshot, error) {
	return metricsquery.MetricChartSnapshot{}, nil
}

func (s *stubReader) ExportMetricChartCSV(context.Context, metricsquery.Caller, metricsquery.MetricChartRef) (metricsquery.ExportResult, error) {
	if s.exportErr != nil {
		return metricsquery.ExportResult{}, s.exportErr
	}
	return metricsquery.ExportResult{CSV: []byte("row_count\n1\n"), Count: 1}, nil
}

func (s *stubReader) QueryFlowMetrics(context.Context, metricsquery.Caller, string, metricsquery.FlowMetricsQueryInput) (metricsquery.FlowMetricsResult, error) {
	return metricsquery.FlowMetricsResult{TimeZone: "UTC", Buckets: []metricsquery.FlowMetricsBucket{}}, nil
}

func TestHandlerRoutesContract(t *testing.T) {
	h := NewHandler(&stubReader{})
	routes := []Route{
		h.QueryPanoramaMetricsRoute(),
		h.DrilldownPanoramaMetricsRoute(),
		h.QueryPanoramaMetricChartRoute(),
		h.DrilldownPanoramaMetricChartRoute(),
		h.QueryProjectViewMetricChartRoute(),
		h.DrilldownProjectViewMetricChartRoute(),
		h.QueryMetricBoardChartRoute(),
		h.DrilldownMetricBoardChartRoute(),
		h.RecordDetailMetricChartsRoute(),
		h.QueryRecordDetailMetricChartRoute(),
		h.DrilldownRecordDetailMetricChartRoute(),
		h.MetricChartSnapshotHistoryRoute(),
		h.MetricChartSnapshotRoute(),
		h.ExportMetricChartCSVRoute(),
	}
	if len(routes) != 14 {
		t.Fatalf("expected 14 routes, got %d", len(routes))
	}
	memberOnly := 0
	memberOrApp := 0
	for _, r := range routes {
		if r.Handler == nil || r.Entry.Method == "" || r.Entry.Path == "" {
			t.Fatalf("incomplete route declaration: %+v", r.Entry)
		}
		switch r.Entry.Credentials {
		case authz.MemberCredentials:
			memberOnly++
		case authz.MemberOrInstallationCredentials:
			memberOrApp++
			if len(r.Entry.ApplicationScopes) != 1 || len(r.Entry.ApplicationScopes[0]) != 1 || r.Entry.ApplicationScopes[0][0] != scopeWorkItemsRead {
				t.Fatalf("unexpected application scopes on %s %s: %v", r.Entry.Method, r.Entry.Path, r.Entry.ApplicationScopes)
			}
		default:
			t.Fatalf("unexpected credentials %v on %s %s", r.Entry.Credentials, r.Entry.Method, r.Entry.Path)
		}
	}
	if memberOnly != 2 || memberOrApp != 12 {
		t.Fatalf("expected 2 member-only and 12 member-or-installation routes, got %d and %d", memberOnly, memberOrApp)
	}
}

func TestExportMetricChartCSVHeadersAndErrors(t *testing.T) {
	reader := &stubReader{}
	var observedCode string
	h := NewHandler(reader, WithErrorCodeObserver(func(_ context.Context, code string) { observedCode = code }))
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	caller := metricsquery.MemberCaller(subject)
	srv := kratoshttp.NewServer()
	route := h.ExportMetricChartCSVRoute()
	srv.Route("/").Handle(route.Entry.Method, route.Entry.Path, func(ctx kratoshttp.Context) error {
		return route.Handler(ctx, caller, "req-1")
	})

	body := `{"chart":{"kind":"project_view","chartId":"019951e3-2c18-7000-8000-000000000011","projectId":"delivery","viewId":"release"}}`
	req := httptest.NewRequest(http.MethodPost, route.Entry.Path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != csvContentType ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="metric-chart.csv"` ||
		rec.Header().Get("X-Exported-Rows") != "1" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected CSV response: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}

	reader.exportErr = errs.Conflict("metric_chart_snapshot_unavailable", "unavailable")
	req = httptest.NewRequest(http.MethodPost, route.Entry.Path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || observedCode != "metric_chart_snapshot_unavailable" {
		t.Fatalf("unexpected error response: %d code=%q body=%s", rec.Code, observedCode, rec.Body.String())
	}
}

func TestQueryFlowMetricsRouteAndValidation(t *testing.T) {
	reader := &stubReader{}
	var observedCode string
	h := NewHandler(reader, WithErrorCodeObserver(func(_ context.Context, code string) { observedCode = code }))
	route := h.QueryFlowMetricsRoute()
	if route.Entry.Method != http.MethodPost || route.Entry.Path != "/open/v1/spaces/{spaceId}/flow-metrics:query" || route.Entry.Credentials != authz.MemberCredentials {
		t.Fatalf("unexpected flow metrics route: %+v", route.Entry)
	}
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	caller := metricsquery.MemberCaller(subject)
	srv := kratoshttp.NewServer()
	srv.Route("/").Handle(route.Entry.Method, route.Entry.Path, func(ctx kratoshttp.Context) error {
		return route.Handler(ctx, caller, "req-flow")
	})

	req := httptest.NewRequest(http.MethodPost, "/open/v1/spaces/space-1/flow-metrics:query",
		strings.NewReader(`{"projectIds":["p1"],"from":"2026-05-01","to":"2026-05-07","granularity":"day"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"timeZone":"UTC"`) {
		t.Fatalf("unexpected flow metrics OK response: %d %s", rec.Code, rec.Body.String())
	}

	for _, bad := range []struct {
		name string
		url  string
		body string
		code string
	}{
		{"query params rejected", "/open/v1/spaces/space-1/flow-metrics:query?foo=1", `{"projectIds":["p1"],"from":"2026-05-01","to":"2026-05-07","granularity":"day"}`, "invalid_query"},
		{"unknown property", "/open/v1/spaces/space-1/flow-metrics:query", `{"projectIds":["p1"],"from":"2026-05-01","to":"2026-05-07","granularity":"day","extra":true}`, errs.CodeInvalidJSON},
		{"missing granularity", "/open/v1/spaces/space-1/flow-metrics:query", `{"projectIds":["p1"],"from":"2026-05-01","to":"2026-05-07"}`, errs.CodeInvalidJSON},
		{"null typeIds", "/open/v1/spaces/space-1/flow-metrics:query", `{"projectIds":["p1"],"typeIds":null,"from":"2026-05-01","to":"2026-05-07","granularity":"day"}`, errs.CodeInvalidJSON},
	} {
		t.Run(bad.name, func(t *testing.T) {
			observedCode = ""
			r := httptest.NewRequest(http.MethodPost, bad.url, strings.NewReader(bad.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || observedCode != bad.code {
				t.Fatalf("got status=%d code=%q body=%s, want 400 %q", w.Code, observedCode, w.Body.String(), bad.code)
			}
		})
	}
}
