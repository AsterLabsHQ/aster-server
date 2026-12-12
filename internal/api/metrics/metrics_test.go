package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	querymetrics "ones.local/backend/internal/app/query/metrics"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

type stubReader struct {
	exportErr error
}

func (s *stubReader) QueryPanoramaMetrics(context.Context, querymetrics.Caller, string, querymetrics.PanoramaMetricQueryInput) (querymetrics.PanoramaMetricResult, error) {
	return querymetrics.PanoramaMetricResult{ViewRevision: querymetrics.PanoramaReadRevision(strings.Repeat("a", 64)), Buckets: []querymetrics.PanoramaMetricBucket{}}, nil
}
func (s *stubReader) DrilldownPanoramaMetrics(context.Context, querymetrics.Caller, string, querymetrics.PanoramaMetricDrilldownInput) (querymetrics.PanoramaMetricDrilldownPage, error) {
	return querymetrics.PanoramaMetricDrilldownPage{Items: []querymetrics.PanoramaMetricDrilldownItem{}}, nil
}
func (s *stubReader) QueryPanoramaMetricChart(context.Context, querymetrics.Caller, string, string) (querymetrics.PanoramaMetricResult, error) {
	return querymetrics.PanoramaMetricResult{ViewRevision: querymetrics.PanoramaReadRevision(strings.Repeat("a", 64)), Buckets: []querymetrics.PanoramaMetricBucket{}}, nil
}
func (s *stubReader) DrilldownPanoramaMetricChart(context.Context, querymetrics.Caller, string, string, querymetrics.PanoramaMetricDrilldownInput) (querymetrics.PanoramaMetricDrilldownPage, error) {
	return querymetrics.PanoramaMetricDrilldownPage{Items: []querymetrics.PanoramaMetricDrilldownItem{}}, nil
}
func (s *stubReader) QueryProjectViewMetricChart(context.Context, querymetrics.Caller, string, string, string) (querymetrics.ProjectViewMetricResult, error) {
	return querymetrics.ProjectViewMetricResult{ViewRevision: querymetrics.ProjectViewReadRevision(strings.Repeat("a", 64)), Buckets: []querymetrics.PanoramaMetricBucket{}}, nil
}
func (s *stubReader) DrilldownProjectViewMetricChart(context.Context, querymetrics.Caller, string, string, string, querymetrics.ProjectViewMetricDrilldownInput) (querymetrics.ProjectViewMetricDrilldownPage, error) {
	return querymetrics.ProjectViewMetricDrilldownPage{Items: []querymetrics.PanoramaMetricDrilldownItem{}}, nil
}
func (s *stubReader) QueryMetricBoardChart(context.Context, querymetrics.Caller, string, string) (querymetrics.MetricBoardChartResult, error) {
	return querymetrics.MetricBoardChartResult{Buckets: []querymetrics.PanoramaMetricBucket{}}, nil
}
func (s *stubReader) DrilldownMetricBoardChart(context.Context, querymetrics.Caller, string, string, querymetrics.MetricBoardChartDrilldownInput) (querymetrics.MetricBoardChartDrilldownPage, error) {
	return querymetrics.MetricBoardChartDrilldownPage{Items: []querymetrics.PanoramaMetricDrilldownItem{}}, nil
}
func (s *stubReader) RecordDetailMetricCharts(context.Context, querymetrics.Caller, string, string) ([]querymetrics.MetricChart, error) {
	return nil, nil
}
func (s *stubReader) QueryRecordDetailMetricChart(context.Context, querymetrics.Caller, string, string, string) (querymetrics.RecordDetailMetricChartResult, error) {
	return querymetrics.RecordDetailMetricChartResult{Buckets: []querymetrics.PanoramaMetricBucket{}}, nil
}
func (s *stubReader) DrilldownRecordDetailMetricChart(context.Context, querymetrics.Caller, string, string, string, querymetrics.RecordDetailMetricChartDrilldownInput) (querymetrics.RecordDetailMetricChartDrilldownPage, error) {
	return querymetrics.RecordDetailMetricChartDrilldownPage{Items: []querymetrics.PanoramaMetricDrilldownItem{}}, nil
}
func (s *stubReader) MetricChartSnapshotHistory(context.Context, querymetrics.Caller, querymetrics.MetricChartRef) ([]querymetrics.MetricChartSnapshot, error) {
	return nil, nil
}
func (s *stubReader) MetricChartSnapshot(context.Context, querymetrics.Caller, string) (querymetrics.MetricChartSnapshot, error) {
	return querymetrics.MetricChartSnapshot{}, nil
}
func (s *stubReader) ExportMetricChartCSV(context.Context, querymetrics.Caller, querymetrics.MetricChartRef) (querymetrics.ExportResult, error) {
	if s.exportErr != nil {
		return querymetrics.ExportResult{}, s.exportErr
	}
	return querymetrics.ExportResult{CSV: []byte("row_count\n1\n"), Count: 1}, nil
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
	caller := querymetrics.MemberCaller(subject)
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
