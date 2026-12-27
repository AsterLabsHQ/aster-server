package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type panoramaMetricsHTTPStore struct {
	testStore
	viewsWriteTestService
	adHoc      *metricsquery.PanoramaMetricQueryInput
	adHocError error
	chart      viewsmodel.MetricChart
	actor      testworld.Actor
	viewID     string
	chartID    string
	queryRun   int
	pivot      *metricsquery.MetricChartPivotResult
}

func metricsCallerPrincipal(caller metricsquery.Caller) testworld.Actor {
	if caller.Subject.Kind() == authz.Installation {
		return testworld.Actor{
			TenantID:       caller.Subject.TenantID(),
			AppID:          caller.Subject.ApplicationID(),
			InstallationID: caller.Subject.InstallationID(),
		}
	}
	return testworld.Actor{
		TenantID: caller.Subject.TenantID(),
		MemberID: caller.Subject.MemberID(),
	}
}

func toQueryMetricsInput(v any) *metricsquery.PanoramaMetricQueryInput {
	if q, ok := v.(*metricsquery.PanoramaMetricQueryInput); ok {
		return q
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out metricsquery.PanoramaMetricQueryInput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return &out
}

func metricsTestErr(err error) error {
	var se *errs.Error
	if errors.As(err, &se) {
		return errs.New(se.Status, se.Code, se.Message)
	}
	return err
}

func (s *panoramaMetricsHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *panoramaMetricsHTTPStore) QueryPanoramaMetrics(_ context.Context, caller metricsquery.Caller, viewID string, input metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricResult, error) {
	s.actor, s.viewID, s.adHoc = metricsCallerPrincipal(caller), viewID, &input
	result := samplePanoramaMetricResult()
	result.Buckets[0].Keys = make([]*string, len(input.Dimensions))
	return result, metricsTestErr(s.adHocError)
}

func (s *panoramaMetricsHTTPStore) DrilldownPanoramaMetrics(context.Context, metricsquery.Caller, string, metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	return metricsquery.PanoramaMetricDrilldownPage{}, nil
}

func (s *panoramaMetricsHTTPStore) DrilldownPanoramaMetricChart(context.Context, metricsquery.Caller, string, string, metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	return metricsquery.PanoramaMetricDrilldownPage{}, nil
}

func (s *panoramaMetricsHTTPStore) QueryProjectViewMetricChart(context.Context, metricsquery.Caller, string, string, string) (metricsquery.ProjectViewMetricResult, error) {
	return metricsquery.ProjectViewMetricResult{}, nil
}

func (s *panoramaMetricsHTTPStore) DrilldownProjectViewMetricChart(context.Context, metricsquery.Caller, string, string, string, metricsquery.ProjectViewMetricDrilldownInput) (metricsquery.ProjectViewMetricDrilldownPage, error) {
	return metricsquery.ProjectViewMetricDrilldownPage{}, nil
}

func (s *panoramaMetricsHTTPStore) QueryMetricBoardChart(context.Context, metricsquery.Caller, string, string) (metricsquery.MetricBoardChartResult, error) {
	return metricsquery.MetricBoardChartResult{}, nil
}

func (s *panoramaMetricsHTTPStore) DrilldownMetricBoardChart(context.Context, metricsquery.Caller, string, string, metricsquery.MetricBoardChartDrilldownInput) (metricsquery.MetricBoardChartDrilldownPage, error) {
	return metricsquery.MetricBoardChartDrilldownPage{}, nil
}

func (s *panoramaMetricsHTTPStore) RecordDetailMetricCharts(context.Context, metricsquery.Caller, string, string) ([]metricsquery.MetricChart, error) {
	return nil, nil
}

func (s *panoramaMetricsHTTPStore) QueryRecordDetailMetricChart(context.Context, metricsquery.Caller, string, string, string) (metricsquery.RecordDetailMetricChartResult, error) {
	return metricsquery.RecordDetailMetricChartResult{}, nil
}

func (s *panoramaMetricsHTTPStore) DrilldownRecordDetailMetricChart(context.Context, metricsquery.Caller, string, string, string, metricsquery.RecordDetailMetricChartDrilldownInput) (metricsquery.RecordDetailMetricChartDrilldownPage, error) {
	return metricsquery.RecordDetailMetricChartDrilldownPage{}, nil
}

func (s *panoramaMetricsHTTPStore) MetricChartSnapshotHistory(context.Context, metricsquery.Caller, metricsquery.MetricChartRef) ([]metricsquery.MetricChartSnapshot, error) {
	return nil, nil
}

func (s *panoramaMetricsHTTPStore) MetricChartSnapshot(context.Context, metricsquery.Caller, string) (metricsquery.MetricChartSnapshot, error) {
	return metricsquery.MetricChartSnapshot{}, nil
}

func (s *panoramaMetricsHTTPStore) ExportMetricChartCSV(context.Context, metricsquery.Caller, metricsquery.MetricChartRef) (metricsquery.ExportResult, error) {
	return metricsquery.ExportResult{}, nil
}

func (s *panoramaMetricsHTTPStore) QueryFlowMetrics(context.Context, metricsquery.Caller, string, metricsquery.FlowMetricsQueryInput) (metricsquery.FlowMetricsResult, error) {
	return metricsquery.FlowMetricsResult{TimeZone: "UTC", Buckets: []metricsquery.FlowMetricsBucket{}}, nil
}

func (s *panoramaMetricsHTTPStore) PanoramaMetricCharts(_ context.Context, actor viewsmodel.Actor, viewID string) ([]viewsmodel.MetricChart, error) {
	s.actor, s.viewID = viewsActorPrincipal(actor), viewID
	if s.chart.ID == "" {
		return nil, nil
	}
	return []viewsmodel.MetricChart{s.chart}, nil
}

func (s *panoramaMetricsHTTPStore) PanoramaMetricChart(_ context.Context, actor viewsmodel.Actor, viewID, chartID string) (viewsmodel.MetricChart, error) {
	s.actor, s.viewID, s.chartID = viewsActorPrincipal(actor), viewID, chartID
	if chartID != s.chart.ID {
		return viewsmodel.MetricChart{}, &errs.Error{Code: "metric_chart_not_found", Status: http.StatusNotFound}
	}
	return s.chart, nil
}

func (s *panoramaMetricsHTTPStore) CreatePanoramaMetricChart(_ context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error) {
	s.actor, s.viewID = viewsActorPrincipal(actor), viewID
	s.chart = viewsmodel.MetricChart{ID: testMetricChartID, Name: input.Name, Revision: 1, Query: &input.Query, Display: &input.Display, Available: true,
		Owner: viewsmodel.MetricChartOwner{Kind: "panorama_view", ID: viewID}, UpdateMode: input.UpdateMode}
	if s.chart.UpdateMode == "" {
		s.chart.UpdateMode = "live"
	}
	return s.chart, nil
}

func (s *panoramaMetricsHTTPStore) UpdatePanoramaMetricChart(ctx context.Context, actor viewsmodel.Actor, viewID, chartID string, input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error) {
	chart, err := s.PanoramaMetricChart(ctx, actor, viewID, chartID)
	if err != nil {
		return viewsmodel.MetricChart{}, err
	}
	if chart.Revision != input.Revision {
		return viewsmodel.MetricChart{}, &errs.Error{Code: "stale_metric_chart_revision", Status: http.StatusConflict}
	}
	chart.Name, chart.Query, chart.Display, chart.Revision = input.Name, &input.Query, &input.Display, input.Revision+1
	chart.UpdateMode = input.UpdateMode
	if chart.UpdateMode == "" {
		chart.UpdateMode = "live"
	}
	s.chart = chart
	return chart, nil
}

func (s *panoramaMetricsHTTPStore) DeletePanoramaMetricChart(ctx context.Context, actor viewsmodel.Actor, viewID, chartID string, revision int64) error {
	chart, err := s.PanoramaMetricChart(ctx, actor, viewID, chartID)
	if err != nil {
		return err
	}
	if chart.Revision != revision {
		return &errs.Error{Code: "stale_metric_chart_revision", Status: http.StatusConflict}
	}
	s.chart = viewsmodel.MetricChart{}
	return nil
}

func (s *panoramaMetricsHTTPStore) QueryPanoramaMetricChart(ctx context.Context, caller metricsquery.Caller, viewID, chartID string) (metricsquery.PanoramaMetricResult, error) {
	chart, err := s.PanoramaMetricChart(ctx, viewsmodel.Actor{Subject: caller.Subject}, viewID, chartID)
	if err != nil {
		return metricsquery.PanoramaMetricResult{}, metricsTestErr(err)
	}
	s.queryRun++
	if !chart.Available {
		return metricsquery.PanoramaMetricResult{}, errs.Conflict("metric_chart_unavailable", "")
	}
	result := samplePanoramaMetricResult()
	if chart.Query != nil {
		result.Buckets[0].Keys = make([]*string, len(chart.Query.Dimensions))
	}
	result.ChartRevision = chart.Revision
	result.Pivot = s.pivot
	return result, nil
}

const testPanoramaMetricReadRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func samplePanoramaMetricResult() metricsquery.PanoramaMetricResult {
	count, total := "1", "9007199254740993.01"
	return metricsquery.PanoramaMetricResult{ViewRevision: testPanoramaMetricReadRevision, Buckets: []metricsquery.PanoramaMetricBucket{{
		Keys: []*string{}, RowCount: 1, Values: map[string]*string{"count": &count, "effort": &total, "missing": nil},
	}}}
}

func sendPanoramaMetricRequest(t *testing.T, server *kratoshttp.Server, method, path, body, token string, status int) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s returned HTTP %d, cache %q: %s", method, path, response.Code, response.Header().Get("Cache-Control"), response.Body)
	}
	return response
}

const testPanoramaMetricView = "/open/v1/panorama-views/portfolio"

const testMetricChartID = "019951e3-2c18-7000-8000-000000000011"

const testMissingMetricChartID = "019951e3-2c18-7000-8000-000000000012"

const testPanoramaCountMeasure = `{"id":"count","operation":"count"}`

const testPanoramaCountQuery = `{"measures":[` + testPanoramaCountMeasure + `]}`

func TestPanoramaMetricQueryTransport(t *testing.T) {
	data := &panoramaMetricsHTTPStore{}
	server := testServer(t, data)
	const path = testPanoramaMetricView + "/metrics:query"
	for _, body := range []string{
		`{}`,
		`{"measures":[]}`,
		`{"measures":null}`,
		`{"measures":[null]}`,
		`{"measures":[{"id":"count","operation":"count","columnId":""}]}`,
		`{"measures":[{"id":"count","operation":"count","columnId":null}]}`,
		`{"measures":[{"id":"bad id","operation":"count"}]}`,
		`{"measures":[{"id":"amt","operation":"sum"}]}`,
		`{"measures":[{"id":"amt","operation":"median","columnId":"money"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `,{"id":"count","operation":"min","columnId":"amt"}]}`,
		`{"measures":[` + strings.Repeat(testPanoramaCountMeasure+`,`, 8) + testPanoramaCountMeasure + `]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"project","columnId":""}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"project","granularity":"week"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"column"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"column","columnId":"due","granularity":"year"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"column","columnId":"a","ColumnId":"b"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"property"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"property","property":"completed_at"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"property","property":"created_at","columnId":"due"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"dimensions":[{"kind":"space"}]}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"sortColumnId":"amt"}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"search":false}`,
		`{"measures":[` + testPanoramaCountMeasure + `],"filter":{"fieldId":"effort","FieldId":"budget","operator":"is_set"}}`,
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, path, body, testToken, http.StatusBadRequest)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, testPanoramaCountQuery, "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, testPanoramaCountQuery, oauthTestAccessToken, http.StatusForbidden)
	if data.adHoc != nil {
		t.Fatal("invalid or unauthorized metric query reached the store")
	}
	const valid = `{"search":"completion","filter":{"fieldId":"effort","operator":"gte","value":9007199254740993.01},"dimensions":[{"kind":"column","columnId":"status"}],"measures":[` + testPanoramaCountMeasure + `,{"id":"effort","operation":"sum","columnId":"effort"},{"id":"missing","operation":"avg","columnId":"estimate"}]}`
	result := sendPanoramaMetricRequest(t, server, http.MethodPost, path, valid, testToken, http.StatusOK)
	input := data.adHoc
	if data.actor.MemberID != "member" || data.viewID != "portfolio" || input == nil || input.Search != "completion" || len(input.Dimensions) != 1 ||
		input.Dimensions[0].Kind != "column" || input.Dimensions[0].ColumnID != "status" || input.Filter == nil || string(input.Filter.Value) != "9007199254740993.01" ||
		len(input.Measures) != 3 || input.Measures[1].Operation != "sum" || input.Measures[1].ColumnID != "effort" {
		t.Fatalf("ad hoc metric input changed in transport: %+v", data.adHoc)
	}
	for _, fragment := range []string{`"viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`, `"keys":[null]`, `"rowCount":1`, `"count":"1"`, `"effort":"9007199254740993.01"`, `"missing":null`} {
		if !strings.Contains(result.Body.String(), fragment) {
			t.Fatalf("metric result omitted %s: %s", fragment, result.Body)
		}
	}
	if strings.Contains(result.Body.String(), `"chartRevision"`) {
		t.Fatalf("ad hoc aggregate exposed a saved chart revision: %s", result.Body)
	}
	const dateBucket = `{"dimensions":[{"kind":"property","property":"created_at","granularity":"week"}],"measures":[` + testPanoramaCountMeasure + `]}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, path, dateBucket, testToken, http.StatusOK)
	if data.adHoc == nil || len(data.adHoc.Dimensions) != 1 || data.adHoc.Dimensions[0].Kind != "property" ||
		data.adHoc.Dimensions[0].Property != "created_at" || data.adHoc.Dimensions[0].Granularity != "week" {
		t.Fatalf("date bucket dimension changed in transport: %+v", data.adHoc)
	}
}

func TestPanoramaMetricChartTransport(t *testing.T) {
	data := &panoramaMetricsHTTPStore{}
	server := testServer(t, data)
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const savedQuery = chart + ":query"
	const settings = `{"name":"Final review","display":{"type":"table"},"query":` + testPanoramaCountQuery
	send := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return sendPanoramaMetricRequest(t, server, method, path, body, testToken, status)
	}
	if response := send(http.MethodGet, charts, "", http.StatusOK); strings.TrimSpace(response.Body.String()) != `{"items":[]}` {
		t.Fatalf("empty metric charts did not serialize as an array: %s", response.Body)
	}
	for _, invalid := range []string{
		settings + `,"revision":1}`,
		settings + `,"rebindFields":true}`,
		settings + `,"columnBindings":{}}`,
		`{"name":"","display":{"type":"table"},"query":` + testPanoramaCountQuery + `}`,
		`{"name":"Missing display","query":` + testPanoramaCountQuery + `}`,
		`{"name":"Chart"}`,
		`{"name":"Chart","display":{"type":"table"},"query":{"measures":[],"limit":50}}`,
	} {
		send(http.MethodPost, charts, invalid, http.StatusBadRequest)
	}
	if data.chart.ID != "" {
		t.Fatal("malformed chart create reached the store")
	}
	created := send(http.MethodPost, charts, settings+`}`, http.StatusCreated)
	if created.Header().Get("Location") != chart || data.chart.ID != testMetricChartID || data.chart.Revision != 1 || data.chart.Query == nil ||
		len(data.chart.Query.Measures) != 1 || data.actor.MemberID != "member" || data.viewID != "portfolio" ||
		!strings.Contains(created.Body.String(), `"owner":{"kind":"panorama_view","id":"portfolio"}`) ||
		!strings.Contains(created.Body.String(), `"display":{"type":"table"}`) {
		t.Fatalf("saved chart or its location did not roundtrip: %s", created.Body)
	}
	if response := send(http.MethodGet, chart, "", http.StatusOK); !strings.Contains(response.Body.String(), `"available":true`) {
		t.Fatalf("saved chart is missing availability: %s", response.Body)
	}
	send(http.MethodPut, chart, settings+`}`, http.StatusBadRequest)
	send(http.MethodPut, chart, settings+`,"revision":1,"columnBindings":{}}`, http.StatusBadRequest)
	stale := send(http.MethodPut, chart, settings+`,"revision":2}`, http.StatusConflict)
	if !strings.Contains(stale.Body.String(), `"stale_metric_chart_revision"`) {
		t.Fatalf("stale chart update was not preserved: %s", stale.Body)
	}
	updated := send(http.MethodPut, chart, settings+`,"revision":1,"rebindFields":true}`, http.StatusOK)
	if !strings.Contains(updated.Body.String(), `"revision":2`) {
		t.Fatalf("chart update did not return the new revision: %s", updated.Body)
	}
	for _, invalid := range []string{`{"search":"override"}`, `null`, `{} {}`, `[]`} {
		send(http.MethodPost, savedQuery, invalid, http.StatusBadRequest)
	}
	send(http.MethodPost, savedQuery+"?search=override", "", http.StatusBadRequest)
	if data.queryRun != 0 {
		t.Fatal("invalid saved query reached the store")
	}
	// A read-only user can execute a chart without seeing how it was authored.
	data.chart.Query = nil
	listed := send(http.MethodGet, charts, "", http.StatusOK)
	if strings.Contains(listed.Body.String(), `"query"`) || !strings.Contains(listed.Body.String(), `"available":true`) ||
		!strings.Contains(listed.Body.String(), `"display":{"type":"table"}`) {
		t.Fatalf("chart summary changed the store's privacy projection: %s", listed.Body)
	}
	for _, body := range []string{"", `{}`} {
		result := send(http.MethodPost, savedQuery, body, http.StatusOK)
		if !strings.Contains(result.Body.String(), `"chartRevision":2`) || !strings.Contains(result.Body.String(), `"viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`) {
			t.Fatalf("saved aggregate omitted a chart or view revision: %s", result.Body)
		}
	}
	if data.queryRun != 2 || data.chartID != testMetricChartID {
		t.Fatalf("saved query route did not resolve its exact chart identifier: %+v", data)
	}
	for _, path := range []string{charts, chart} {
		result := sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", oauthTestAccessToken, http.StatusOK)
		if !data.actor.IsApplication() || strings.Contains(result.Body.String(), `"query"`) ||
			!strings.Contains(result.Body.String(), `"available":true`) {
			t.Fatalf("application could not read saved panorama chart metadata: %s", result.Body)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, savedQuery, "", oauthTestAccessToken, http.StatusOK)
	if !data.actor.IsApplication() || data.chartID != testMetricChartID || data.queryRun != 3 {
		t.Fatalf("saved query route lost application or chart identity: %+v", data)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, charts, settings+`}`, oauthTestAccessToken, http.StatusForbidden)
	sendPanoramaMetricRequest(t, server, http.MethodGet, charts+"/recycle-bin", "", oauthTestAccessToken, http.StatusForbidden)
	data.chart.Available = false
	unavailable := send(http.MethodPost, savedQuery, "", http.StatusConflict)
	if !strings.Contains(unavailable.Body.String(), `"metric_chart_unavailable"`) {
		t.Fatalf("unavailable chart error was not preserved: %s", unavailable.Body)
	}
	send(http.MethodGet, charts+"/"+testMissingMetricChartID, "", http.StatusNotFound)
	send(http.MethodDelete, chart+"?revision=1&revision=2", "", http.StatusBadRequest)
	send(http.MethodDelete, chart+"?revision=2&unknown=1", "", http.StatusBadRequest)
	send(http.MethodDelete, chart+"?revision=1", "", http.StatusConflict)
	deleted := send(http.MethodDelete, chart+"?revision=2", "", http.StatusNoContent)
	if data.chart.ID != "" || deleted.Body.Len() != 0 {
		t.Fatalf("chart deletion left a resource or response body: %s", deleted.Body)
	}
}

func TestPanoramaMetricMeasureFilterTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drilldown = testPanoramaMetricView + "/metrics:drilldown"
	const measure = `{"id":"effort","operation":"sum","columnId":"budget","filter":`
	const cutoff = `{"fieldId":"budget","operator":"gte","value":9007199254740993.01}`
	const count = `{"id":"ready","operation":"count","filter":{"fieldId":"stage","operator":"eq","value":"Ready"}}`
	withFilter := func(filter string) string {
		return `{"measures":[` + measure + filter + `},` + count + `,` + testPanoramaCountMeasure + `]}`
	}
	for _, invalid := range []string{
		`null`, `true`, `[]`, `{"all":[]}`, `{"all":[null]}`,
		`{"fieldId":"budget","FieldId":"other","operator":"is_set"}`,
		`{"fieldId":false,"operator":"is_set"}`,
		`{"fieldId":"budget","operator":"is_set","unexpected":0}`,
		strings.Repeat(`{"all":[`, 4) + cutoff + strings.Repeat(`]}`, 4),
		`{"any":[` + strings.Repeat(cutoff+`,`, viewsmodel.MaxRecordFilterNodes-1) + cutoff + `]}`,
	} {
		query := withFilter(invalid)
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Review","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Review","display":{"type":"table"},"query":`+query+`,"revision":1}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":[],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusBadRequest)
	}
	if data.adHoc != nil || data.chart.ID != "" || data.input != nil {
		t.Fatal("a malformed measure filter reached storage")
	}
	query := withFilter(cutoff)
	assertMeasures := func(raw any) {
		input := toQueryMetricsInput(raw)
		t.Helper()
		if input == nil || len(input.Measures) != 3 || input.Measures[0].Filter == nil || input.Measures[0].Filter.FieldID != "budget" ||
			string(input.Measures[0].Filter.Value) != "9007199254740993.01" ||
			input.Measures[1].Filter == nil || input.Measures[1].Filter.FieldID != "stage" || string(input.Measures[1].Filter.Value) != `"Ready"` ||
			input.Measures[2].Filter != nil || input.Filter != nil {
			t.Fatalf("measure filters were dropped, changed, or promoted to the global filter: %+v", input)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusOK)
	assertMeasures(data.adHoc)
	sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Review","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusCreated)
	assertMeasures(data.chart.Query)
	updated := sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Review revision","display":{"type":"table"},"query":`+query+`,"revision":1}`, testToken, http.StatusOK)
	assertMeasures(data.chart.Query)
	if !strings.Contains(updated.Body.String(), `"filter":`+cutoff) || !strings.Contains(updated.Body.String(), `"revision":2`) {
		t.Fatalf("saved query did not roundtrip its measure filter: %s", updated.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":[],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusOK)
	assertMeasures(data.input.Query)
}

func TestComposedPanoramaMetricTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drilldown = testPanoramaMetricView + "/metrics:drilldown"
	const savedDrilldown = chart + ":drilldown"
	const formula = `{"operator":"divide","left":{"measureId":"scaled"},"right":{"measureId":"base-count"}}`
	const baseMetrics = `{"id":"base-count","operation":"count"},{"id":"base-effort","operation":"sum","columnId":"effort"}`
	withFormula := func(member string) string {
		return `{"measures":[` + member + `,` + baseMetrics + `]}`
	}
	const prefix = `{"id":"ratio","operation":"formula"`
	const formulaStart = `{"operator":"divide","left":{"measureId":"base-effort"},"right":`
	for _, member := range []string{
		prefix + `}`,
		prefix + `,"formula":null}`,
		prefix + `,"columnId":"","formula":` + formula + `}`,
		prefix + `,"filter":{"fieldId":"effort","operator":"is_set"},"formula":` + formula + `}`,
		`{"id":"ratio","operation":"count","formula":` + formula + `}`,
		`{"id":"ratio","operation":"sum","columnId":"effort","formula":` + formula + `}`,
		prefix + `,"formula":{"operator":"power","left":{"value":"1"},"right":{"value":"2"}}}`,
		prefix + `,"formula":{"operator":"divide","left":{"value":"1"}}}`,
		prefix + `,"formula":{"operator":"divide","Operator":"multiply","left":{"value":"1"},"right":{"value":"2"}}}`,
		prefix + `,"formula":` + formulaStart + `{"measureId":"base-count","value":"2"}}}`,
		prefix + `,"formula":` + formulaStart + `{}}}`,
		prefix + `,"formula":` + formulaStart + `{"value":9007199254740993.01}}}`,
		prefix + `,"formula":` + formulaStart + `{"value":null}}}`,
		prefix + `,"formula":` + formulaStart + `{"value":"01"}}}`,
		prefix + `,"formula":` + formulaStart + `{"value":"NaN"}}}`,
		prefix + `,"formula":` + formulaStart + `{"value":"` + strings.Repeat("1", 4097) + `"}}}`,
		prefix + `,"formula":` + formulaStart + `{"measureId":"bad id"}}}`,
	} {
		query := withFormula(member)
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Review","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Review","display":{"type":"table"},"query":`+query+`,"revision":1}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":[],"measureId":"ratio","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusBadRequest)
	}
	if data.adHoc != nil || data.chart.ID != "" || data.input != nil {
		t.Fatal("a malformed metric formula reached storage")
	}
	const literal = "9007199254740993.01e+2"
	const scaled = `{"id":"scaled","operation":"formula","formula":{"operator":"multiply","left":{"measureId":"base-effort"},"right":{"value":"` + literal + `"}}}`
	query := withFormula(prefix + `,"formula":` + formula + `},` + scaled)
	assertFormula := func(raw any) {
		input := toQueryMetricsInput(raw)
		t.Helper()
		if input == nil || len(input.Measures) != 4 || input.Measures[0].Formula == nil || input.Measures[1].Formula == nil {
			t.Fatalf("formula measures were dropped: %+v", input)
		}
		ratio, scaled := input.Measures[0].Formula, input.Measures[1].Formula
		if ratio.Operator != "divide" || ratio.Left.MeasureID != "scaled" || ratio.Right.MeasureID != "base-count" ||
			scaled.Operator != "multiply" || scaled.Left.MeasureID != "base-effort" || scaled.Right.Value == nil || *scaled.Right.Value != literal {
			t.Fatalf("forward references or exact literal changed: %+v %+v", ratio, scaled)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusOK)
	assertFormula(data.adHoc)
	sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Review","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusCreated)
	assertFormula(data.chart.Query)
	sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Review revision","display":{"type":"table"},"query":`+query+`,"revision":1}`, testToken, http.StatusOK)
	assertFormula(data.chart.Query)
	adHoc := sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":[],"measureId":"ratio","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusOK)
	assertFormula(data.input.Query)
	saved := sendPanoramaMetricRequest(t, server, http.MethodPost, savedDrilldown, `{"keys":[],"measureId":"ratio","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","chartRevision":5}`, testToken, http.StatusOK)
	for _, response := range []string{adHoc.Body.String(), saved.Body.String()} {
		if !strings.Contains(response, `"contributions":{"base-count":"1","base-effort":"9007199254740993.01"}`) || strings.Contains(response, `"contribution"`) {
			t.Fatalf("formula drilldown changed the per-base contribution shape: %s", response)
		}
	}

	operand := `{"value":"` + strings.Repeat("1", 4096) + `"}`
	measures := make([]string, 8)
	for i := range measures {
		measures[i] = `{"id":"` + string(rune('a'+i)) + `","operation":"formula","formula":{"operator":"subtract","left":` + operand + `,"right":` + operand + `}}`
	}
	maxQuery := `{"measures":[` + strings.Join(measures, ",") + `]}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, maxQuery, testToken, http.StatusOK)
	sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Max literals","display":{"type":"table"},"query":`+maxQuery+`}`, testToken, http.StatusCreated)
	sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Max literals","display":{"type":"table"},"query":`+maxQuery+`,"revision":1}`, testToken, http.StatusOK)
}

func TestPanoramaMetricObjectTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drilldown = testPanoramaMetricView + "/metrics:drilldown"
	const savedDrilldown = chart + ":drilldown"
	for _, invalid := range []string{`null`, `true`, `1`, `""`, `"Node"`, `"task"`, `{"kind":"node"}`} {
		query := `{"object":` + invalid + `,"measures":[` + testPanoramaCountMeasure + `]}`
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Review","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Review","display":{"type":"table"},"query":`+query+`,"revision":1}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":[],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusBadRequest)
	}
	for _, invalid := range []string{`{"Object":"node","measures":[` + testPanoramaCountMeasure + `]}`, `{"object":"node","object":"subtask","measures":[` + testPanoramaCountMeasure + `]}`} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, invalid, testToken, http.StatusBadRequest)
	}
	if data.adHoc != nil || data.chart.ID != "" || data.input != nil {
		t.Fatal("invalid metric object reached storage")
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, testPanoramaCountQuery, testToken, http.StatusOK)
	if data.adHoc == nil || data.adHoc.Object != "" {
		t.Fatalf("omitted object changed before store normalization: %+v", data.adHoc)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, `{"object":"work_item","measures":[`+testPanoramaCountMeasure+`]}`, testToken, http.StatusOK)
	if data.adHoc.Object != "work_item" {
		t.Fatalf("explicit work item request did not reach storage: %+v", data.adHoc)
	}
	const nodeQuery = `{"object":"node","search":"Parent title","filter":{"fieldId":"name","operator":"contains","value":"Review"},"dimensions":[{"kind":"column","columnId":"status"}],"measures":[{"id":"minutes","operation":"sum","columnId":"estimatedMinutes"}]}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, nodeQuery, testToken, http.StatusOK)
	if data.adHoc.Object != "node" || data.adHoc.Search != "Parent title" || data.adHoc.Filter == nil || data.adHoc.Filter.FieldID != "name" ||
		len(data.adHoc.Dimensions) != 1 || data.adHoc.Dimensions[0].ColumnID != "status" || data.adHoc.Measures[0].ColumnID != "estimatedMinutes" {
		t.Fatalf("node metric selection changed in transport: %+v", data.adHoc)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Review nodes","display":{"type":"table"},"query":`+nodeQuery+`}`, testToken, http.StatusCreated)
	if data.chart.Query == nil || data.chart.Query.Object != "node" {
		t.Fatalf("node metric was lost when saving the chart: %+v", data.chart)
	}
	nodeResponse := sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":["active"],"measureId":"minutes","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+nodeQuery+`}`, testToken, http.StatusOK)
	var page metricsquery.PanoramaMetricDrilldownPage
	if err := json.Unmarshal(nodeResponse.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("invalid node drilldown response: %v %s", err, nodeResponse.Body)
	}
	node := page.Items[0]
	if node.Object == nil || node.Object.Kind != "node" || node.Object.ID != "review-node" || node.Object.ParentRecordID != "parent-record" ||
		node.Record.ID != "parent-record" || node.Object.Name != "Review" || node.Object.Status != "active" ||
		node.Object.EstimatedMinutes == nil || *node.Object.EstimatedMinutes != 0 || node.Contribution != "0" {
		t.Fatalf("unexpected projected node detail or zero estimate: %s", nodeResponse.Body)
	}
	const childQuery = `{"object":"subtask","measures":[` + testPanoramaCountMeasure + `]}`
	sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Review tasks","display":{"type":"table"},"query":`+childQuery+`,"revision":1}`, testToken, http.StatusOK)
	if data.chart.Query == nil || data.chart.Query.Object != "subtask" {
		t.Fatalf("subtask selection was lost on chart edit: %+v", data.chart)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, savedDrilldown, `{"object":"node","keys":[],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","chartRevision":5}`, testToken, http.StatusBadRequest)
	childResponse := sendPanoramaMetricRequest(t, server, http.MethodPost, savedDrilldown, `{"keys":[],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","chartRevision":5}`, testToken, http.StatusOK)
	page = metricsquery.PanoramaMetricDrilldownPage{}
	if err := json.Unmarshal(childResponse.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("invalid subtask drilldown response: %v %s", err, childResponse.Body)
	}
	child := page.Items[0]
	if data.input.Query != nil || child.Object == nil || child.Object.Kind != "subtask" || child.Object.ID != "child-record" ||
		child.Record.ID != "child-record" || child.Object.ParentRecordID != "parent-record" || child.Contribution != "1" ||
		child.Object.EstimatedMinutes != nil || strings.Contains(childResponse.Body.String(), `"estimatedMinutes"`) {
		t.Fatalf("unexpected projected subtask or missing estimate: %s", childResponse.Body)
	}
	workItems := sendPanoramaMetricRequest(t, server, http.MethodPost, drilldown, `{"keys":[],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+testPanoramaCountQuery+`}`, testToken, http.StatusOK)
	if strings.Contains(workItems.Body.String(), `"object"`) {
		t.Fatalf("work item drilldown included an expanded object: %s", workItems.Body)
	}
}

func TestPanoramaMetricAllocationTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drill = testPanoramaMetricView + "/metrics:drilldown"
	const rangeStart = `{"object":"node","dateRange":`
	const rangeEnd = `,"measures":[{"id":"allocated","operation":"sum","columnId":"allocatedMinutes"}]}`
	for _, bounds := range []string{
		`null`, `[]`, `"2024-02-29"`, `{}`, `{"startDate":"2024-02-29"}`, `{"endDate":"2024-02-29"}`,
		`{"startDate":null,"endDate":"2024-02-29"}`, `{"startDate":"2024-02-29","endDate":2}`,
		`{"startDate":"2024-02-29","endDate":"2024-02-29","dueDate":"2024-03-01"}`,
		`{"startDate":"2024-02-29","StartDate":"2024-03-01","endDate":"2024-03-01"}`,
	} {
		query := rangeStart + bounds + rangeEnd
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Capacity","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Capacity","revision":1,"display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, drill, `{"keys":[],"measureId":"allocated","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusBadRequest)
	}
	if data.adHoc != nil || data.chart.ID != "" || data.input != nil {
		t.Fatal("malformed metric date range reached storage")
	}
	data.adHocError = &errs.Error{Code: "invalid_panorama_metric_date_range", Status: http.StatusBadRequest}
	invalidDate := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, rangeStart+`{"startDate":"2024-02-30","endDate":"2024-03-01"}`+rangeEnd, testToken, http.StatusBadRequest)
	if data.adHoc == nil || data.adHoc.DateRange == nil || data.adHoc.DateRange.StartDate != "2024-02-30" ||
		!strings.Contains(invalidDate.Body.String(), `"invalid_panorama_metric_date_range"`) {
		t.Fatalf("domain date range validation was masked: %s", invalidDate.Body)
	}
	data.adHocError = nil
	const query = rangeStart + `{"startDate":"2024-02-29","endDate":"2024-02-29"}` + rangeEnd
	checkRange := func(raw any, object string) {
		input := toQueryMetricsInput(raw)
		t.Helper()
		if input == nil || input.DateRange == nil || input.Object != object || input.DateRange.StartDate != "2024-02-29" || input.DateRange.EndDate != "2024-02-29" ||
			len(input.Measures) != 1 || input.Measures[0].ColumnID != "allocatedMinutes" {
			t.Fatalf("one-day allocation query changed in transport: %+v", input)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusOK)
	checkRange(data.adHoc, "node")
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Capacity","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusCreated)
	checkRange(data.chart.Query, "node")
	if !strings.Contains(created.Body.String(), `"dateRange":{"startDate":"2024-02-29","endDate":"2024-02-29"}`) {
		t.Fatalf("saved chart did not roundtrip its allocation range: %s", created.Body)
	}
	node := sendPanoramaMetricRequest(t, server, http.MethodPost, drill, `{"keys":[],"measureId":"allocated","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+query+`}`, testToken, http.StatusOK)
	checkRange(data.input.Query, "node")
	var page metricsquery.PanoramaMetricDrilldownPage
	if err := json.Unmarshal(node.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("unexpected allocation drilldown response: %v %s", err, node.Body)
	}
	item := page.Items[0]
	if item.Object == nil || item.Object.AllocatedMinutes == nil || *item.Object.AllocatedMinutes != "15.5" || item.Contribution != "15.5" ||
		item.Object.PlannedStartDate != "2024-02-29" || item.Object.PlannedDueDate != "2024-03-01" {
		t.Fatalf("date range output lost its decimal or planned dates: %s", node.Body)
	}
	subtaskQuery := strings.Replace(query, `"node"`, `"subtask"`, 1)
	sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Task capacity","revision":1,"display":{"type":"table"},"query":`+subtaskQuery+`}`, testToken, http.StatusOK)
	checkRange(data.chart.Query, "subtask")
}

func TestPanoramaMetricActualTimeTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drill = testPanoramaMetricView + "/metrics:drilldown"
	const queryStart = `{"object":"node","actualDateRange":`
	const queryEnd = `,"dateRange":{"startDate":"2024-03-01","endDate":"2024-03-31"},"measures":[{"id":"actual","operation":"sum","columnId":"actualMinutes"}]}`
	const drillStart = `{"keys":[],"measureId":"actual","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`
	for _, bounds := range []string{
		`null`, `[]`, `{}`, `{"startDate":"2024-02-29"}`, `{"endDate":"2024-02-29"}`,
		`{"startDate":null,"endDate":"2024-02-29"}`, `{"startDate":"2024-02-29","endDate":2}`,
		`{"startDate":"2024-02-29","endDate":"2024-02-29","other":true}`,
		`{"startDate":"2024-02-29","StartDate":"2024-03-01","endDate":"2024-03-01"}`,
	} {
		query := queryStart + bounds + queryEnd
		sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Actual time","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Actual time","revision":1,"display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusBadRequest)
		sendPanoramaMetricRequest(t, server, http.MethodPost, drill, drillStart+query+`}`, testToken, http.StatusBadRequest)
	}
	if data.adHoc != nil || data.chart.ID != "" || data.input != nil {
		t.Fatal("malformed actual range reached metric storage")
	}
	data.adHocError = &errs.Error{Code: "invalid_panorama_metric_actual_date_range", Status: http.StatusBadRequest}
	invalid := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, queryStart+`{"startDate":"2024-02-30","endDate":"2024-03-01"}`+queryEnd, testToken, http.StatusBadRequest)
	if data.adHoc == nil || data.adHoc.ActualDateRange == nil || data.adHoc.ActualDateRange.StartDate != "2024-02-30" ||
		!strings.Contains(invalid.Body.String(), `"code":"invalid_panorama_metric_actual_date_range"`) {
		t.Fatalf("actual date range domain error was masked: %s", invalid.Body)
	}
	data.adHocError = nil
	const rangeJSON = `{"startDate":"2024-02-29","endDate":"2024-02-29"}`
	const query = queryStart + rangeJSON + queryEnd
	checkQuery := func(raw any, object string) {
		input := toQueryMetricsInput(raw)
		t.Helper()
		if input == nil || input.Object != object || input.ActualDateRange == nil || input.DateRange == nil ||
			input.ActualDateRange.StartDate != "2024-02-29" || input.ActualDateRange.EndDate != "2024-02-29" ||
			input.DateRange.StartDate != "2024-03-01" || input.DateRange.EndDate != "2024-03-31" ||
			len(input.Measures) != 1 || input.Measures[0].ColumnID != "actualMinutes" {
			t.Fatalf("actual and planned date ranges changed in transport: %+v", input)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusOK)
	checkQuery(data.adHoc, "node")
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Actual time","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusCreated)
	if !strings.Contains(created.Body.String(), `"actualDateRange":`+rangeJSON) {
		t.Fatalf("saved chart did not round-trip its recorded range: %s", created.Body)
	}
	checkQuery(data.chart.Query, "node")
	node := sendPanoramaMetricRequest(t, server, http.MethodPost, drill, drillStart+query+`}`, testToken, http.StatusOK)
	checkQuery(data.input.Query, "node")
	if !strings.Contains(node.Body.String(), `"actualMinutes":75`) || !strings.Contains(node.Body.String(), `"contribution":"75"`) ||
		strings.Contains(node.Body.String(), `"entries"`) || strings.Contains(node.Body.String(), `"memberId"`) {
		t.Fatalf("node drilldown changed actual-time projection: %s", node.Body)
	}
	subtaskQuery := strings.Replace(query, `"node"`, `"subtask"`, 1)
	sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Subtask actual time","revision":1,"display":{"type":"table"},"query":`+subtaskQuery+`}`, testToken, http.StatusOK)
	checkQuery(data.chart.Query, "subtask")
	data.chart.Revision = 5
	child := sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":drilldown", `{"keys":[],"measureId":"actual","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","chartRevision":5}`, testToken, http.StatusOK)
	if !strings.Contains(child.Body.String(), `"actualMinutes":0`) || !strings.Contains(child.Body.String(), `"contribution":"0"`) {
		t.Fatalf("zero actual minutes were omitted from saved drilldown: %s", child.Body)
	}
	estimate := sendPanoramaMetricRequest(t, server, http.MethodPost, drill, `{"keys":[],"measureId":"estimate","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":{"object":"node","measures":[{"id":"estimate","operation":"sum","columnId":"estimatedMinutes"}]}}`, testToken, http.StatusOK)
	if strings.Contains(estimate.Body.String(), `"actualMinutes"`) {
		t.Fatalf("unused actual time appeared in drilldown: %s", estimate.Body)
	}
}

func TestPanoramaMetricContributorTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drill = testPanoramaMetricView + "/metrics:drilldown"
	const dates = `{"startDate":"2024-02-29","endDate":"2024-03-01"}`
	const nodeQuery = `{"object":"node_contributor","actualDateRange":` + dates +
		`,"dimensions":[{"kind":"column","columnId":"memberId"}],"measures":[` + testPanoramaCountMeasure + `]}`
	for _, query := range []string{
		strings.Replace(nodeQuery, `"node_contributor"`, `"Node_contributor"`, 1),
		strings.Replace(nodeQuery, dates, `null`, 1),
		strings.Replace(nodeQuery, dates, `{"startDate":"2024-02-29"}`, 1),
		strings.Replace(nodeQuery, `"actualDateRange":`, `"actualDateRange":null,"actualDateRange":`, 1),
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed contributor query returned the wrong error: %s", response.Body)
		}
	}
	if data.adHoc != nil {
		t.Fatal("invalid contributor query reached Store")
	}
	data.adHocError = &errs.Error{Code: "panorama_metric_contributor_limit", Status: http.StatusBadRequest}
	overflow := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, nodeQuery, testToken, http.StatusBadRequest)
	if !strings.Contains(overflow.Body.String(), `"code":"panorama_metric_contributor_limit"`) {
		t.Fatalf("Store pair limit was masked: %s", overflow.Body)
	}
	data.adHocError = nil
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, nodeQuery, testToken, http.StatusOK)
	if data.adHoc == nil || data.adHoc.Object != "node_contributor" || len(data.adHoc.Dimensions) != 1 || data.adHoc.Dimensions[0].ColumnID != "memberId" ||
		data.adHoc.ActualDateRange == nil || data.adHoc.ActualDateRange.StartDate != "2024-02-29" || data.adHoc.ActualDateRange.EndDate != "2024-03-01" ||
		len(data.adHoc.Measures) != 1 || data.adHoc.Measures[0].Operation != "count" {
		t.Fatalf("count-only query lost contributor grouping or dates: %+v", data.adHoc)
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Node contributors","display":{"type":"table"},"query":`+nodeQuery+`}`, testToken, http.StatusCreated)
	if data.chart.Query == nil || data.chart.Query.Object != "node_contributor" || !strings.Contains(created.Body.String(), `"actualDateRange":`+dates) {
		t.Fatalf("saved chart did not round-trip the contributor query: %s", created.Body)
	}
	node := sendPanoramaMetricRequest(t, server, http.MethodPost, drill, `{"keys":["former-assignee"],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":`+nodeQuery+`}`, testToken, http.StatusOK)
	assertDrilldown := func(response *httptest.ResponseRecorder, kind, recordID, objectID, contribution string) {
		t.Helper()
		var page metricsquery.PanoramaMetricDrilldownPage
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
			t.Fatalf("invalid contributor drilldown: %v %s", err, response.Body)
		}
		item := page.Items[0]
		if item.Object == nil || item.Object.Kind != kind || item.Object.MemberID != "former-assignee" || item.Record.ID != recordID ||
			item.Object.ID != objectID || item.Object.ParentRecordID != "parent-record" || item.Object.ActualMinutes == nil || *item.Object.ActualMinutes != 75 ||
			item.Object.EntryCount == nil || *item.Object.EntryCount != 2 || item.Contribution != contribution {
			t.Fatalf("contributor identity or measures changed in drilldown: %s", response.Body)
		}
		for _, omitted := range []string{`"entries"`, `"entryId"`, `"description"`, `"workDate"`, `"estimatedMinutes"`, `"allocatedMinutes"`, `"plannedStartDate"`, `"plannedDueDate"`} {
			if strings.Contains(response.Body.String(), omitted) {
				t.Fatalf("contributor drilldown included %s: %s", omitted, response.Body)
			}
		}
	}
	assertDrilldown(node, "node_contributor", "parent-record", "review-node", "1")

	const childQuery = `{"object":"subtask_contributor","measures":[{"id":"entry-count","operation":"sum","columnId":"entryCount"}]}`
	sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Subtask contributors","revision":1,"display":{"type":"table"},"query":`+childQuery+`}`, testToken, http.StatusOK)
	if data.chart.Query == nil || data.chart.Query.Object != "subtask_contributor" || data.chart.Query.ActualDateRange != nil ||
		len(data.chart.Query.Measures) != 1 || data.chart.Query.Measures[0].ColumnID != "entryCount" {
		t.Fatalf("saved chart changed entry count query: %+v", data.chart.Query)
	}
	data.chart.Revision = 5
	child := sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":drilldown", `{"keys":[],"measureId":"entry-count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","chartRevision":5}`, testToken, http.StatusOK)
	assertDrilldown(child, "subtask_contributor", "child-record", "child-record", "2")
}

func TestPanoramaMetricPersonalPlanTransport(t *testing.T) {
	testPanoramaMetricScheduledTransport(t, "node_personal_plan", "review-node", "member", 120, "30", "2026-01-08")
}

func TestPanoramaMetricPersonalWorkloadTransport(t *testing.T) {
	testPanoramaMetricScheduledTransport(t, "node_personal_workload", "review-node", "member", 150, "80", "2026-01-09")
}

func TestPanoramaMetricTeamWorkloadTransport(t *testing.T) {
	testPanoramaMetricScheduledTransport(t, "node_team_workload", "review-node", "teammate", 180, "90", "2026-01-09")
}

func TestPanoramaMetricWorkItemWorkloadTransport(t *testing.T) {
	t.Run("personal", func(t *testing.T) {
		testPanoramaMetricScheduledTransport(t, "work_item_personal_workload", "parent-record", "member", 90, "45", "2026-01-06")
	})
	t.Run("team", func(t *testing.T) {
		testPanoramaMetricScheduledTransport(t, "work_item_team_workload", "parent-record", "teammate", 70, "35", "2026-01-06")
	})
}

func TestPanoramaMetricDirectSubtaskExpansionTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drill = testPanoramaMetricView + "/metrics:drilldown"
	const selected = `{"keys":[],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	const queryTail = `,"measures":[` + testPanoramaCountMeasure + `]}`
	const personal = `{"object":"work_item_personal_workload","includeDirectSubtasks":true` + queryTail
	const team = `{"object":"work_item_team_workload","includeDirectSubtasks":true` + queryTail
	for _, value := range []string{`null`, `1`, `"true"`, `true,"includeDirectSubtasks":false`} {
		payload := strings.Replace(personal, `:true`, `:`+value, 1)
		for _, request := range []struct{ path, body string }{
			{metrics, payload},
			{charts, `{"name":"Workload","display":{"type":"table"},"query":` + payload + `}`},
			{drill, selected + `,"query":` + payload + `}`},
		} {
			response := sendPanoramaMetricRequest(t, server, http.MethodPost, request.path, request.body, testToken, http.StatusBadRequest)
			if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
				t.Fatalf("malformed expansion flag returned the wrong error: %s", response.Body)
			}
		}
	}
	if data.adHoc != nil || data.input != nil || data.chart.Query != nil {
		t.Fatal("malformed expansion flag reached storage")
	}
	data.adHocError = &errs.Error{Code: "invalid_panorama_metric_query", Status: http.StatusBadRequest}
	response := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, `{"includeDirectSubtasks":true`+queryTail, testToken, http.StatusBadRequest)
	if data.adHoc == nil || !data.adHoc.IncludeDirectSubtasks || !strings.Contains(response.Body.String(), `"code":"invalid_panorama_metric_query"`) {
		t.Fatalf("transport masked the unsupported-object error: %s", response.Body)
	}
	data.adHocError = nil
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, `{"includeDirectSubtasks":false`+queryTail, testToken, http.StatusOK)
	if data.adHoc.IncludeDirectSubtasks {
		t.Fatal("false became an enabled expansion")
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, personal, testToken, http.StatusOK)
	if data.adHoc.Object != "work_item_personal_workload" || !data.adHoc.IncludeDirectSubtasks {
		t.Fatalf("ad hoc workload lost expansion: %+v", data.adHoc)
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"Workload","display":{"type":"table"},"query":`+personal+`}`, testToken, http.StatusCreated)
	updated := sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Team workload","revision":1,"display":{"type":"table"},"query":`+team+`}`, testToken, http.StatusOK)
	for _, result := range []*httptest.ResponseRecorder{created, updated} {
		if !strings.Contains(result.Body.String(), `"includeDirectSubtasks":true`) {
			t.Fatalf("saved chart lost expansion: %s", result.Body)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":query", "", testToken, http.StatusOK)
	adHoc := sendPanoramaMetricRequest(t, server, http.MethodPost, drill, selected+`,"query":`+personal+`}`, testToken, http.StatusOK)
	if data.input.Query == nil || !data.input.Query.IncludeDirectSubtasks {
		t.Fatalf("ad hoc drilldown lost expansion: %+v", data.input)
	}
	data.chart.Revision = 5
	saved := sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":drilldown", selected+`,"chartRevision":5}`, testToken, http.StatusOK)
	for _, result := range []*httptest.ResponseRecorder{adHoc, saved} {
		var page metricsquery.PanoramaMetricDrilldownPage
		if err := json.Unmarshal(result.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
			t.Fatalf("unexpected expanded workload response: %v %s", err, result.Body)
		}
		item := page.Items[0]
		if item.Object == nil || item.Object.ParentRecordID != "parent-record" || item.Object.ID != "child-record" || item.Record.ID != "child-record" {
			t.Fatalf("expanded workload lost child and parent identities: %s", result.Body)
		}
	}
	withoutExpansion := strings.Replace(team, `,"includeDirectSubtasks":true`, "", 1)
	cleared := sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"Team workload","revision":5,"display":{"type":"table"},"query":`+withoutExpansion+`}`, testToken, http.StatusOK)
	if data.chart.Query.IncludeDirectSubtasks || strings.Contains(cleared.Body.String(), `"includeDirectSubtasks"`) {
		t.Fatalf("replacing the chart query did not clear expansion: %s", cleared.Body)
	}
}

func testPanoramaMetricScheduledTransport(t *testing.T, kind, objectID, memberID string, estimate int, allocation, due string) {
	t.Helper()
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const metrics = testPanoramaMetricView + "/metrics:query"
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const drill = testPanoramaMetricView + "/metrics:drilldown"
	const dates = `{"startDate":"2026-01-05","endDate":"2026-01-05"}`
	query := `{"object":"` + kind + `","dateRange":` + dates +
		`,"dimensions":[{"kind":"column","columnId":"memberId"}],"measures":[{"id":"capacity","operation":"sum","columnId":"allocatedMinutes"}]}`
	selected := `{"keys":["` + memberID + `"],"measureId":"capacity","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, oauthTestAccessToken, http.StatusForbidden)
	for _, invalid := range []string{
		strings.Replace(query, kind, strings.ToUpper(kind), 1),
		strings.Replace(query, dates, `null`, 1),
		strings.Replace(query, dates, `{"startDate":"2026-01-05"}`, 1),
		strings.Replace(query, `"dateRange":`, `"memberId":"other-member","dateRange":`, 1),
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, invalid, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed personal plan metric returned the wrong error: %s", response.Body)
		}
	}
	if data.adHoc != nil {
		t.Fatal("application or malformed request reached personal metric storage")
	}
	for _, invalid := range []struct{ from, to, code string }{
		{`"dateRange":`, `"actualDateRange":`, "invalid_panorama_metric_actual_date_range"},
		{`"allocatedMinutes"`, `"actualMinutes"`, "invalid_panorama_view_column"},
		{`"allocatedMinutes"`, `"entryCount"`, "invalid_panorama_view_column"},
	} {
		data.adHocError = &errs.Error{Code: invalid.code, Status: http.StatusBadRequest}
		body := strings.Replace(query, invalid.from, invalid.to, 1)
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, body, testToken, http.StatusBadRequest)
		if data.adHoc == nil || data.adHoc.Object != kind || !strings.Contains(response.Body.String(), `"code":"`+invalid.code+`"`) {
			t.Fatalf("the transport masked a personal plan domain check: %s", response.Body)
		}
	}
	data.adHocError = nil
	sendPanoramaMetricRequest(t, server, http.MethodPost, metrics, query, testToken, http.StatusOK)
	if input := data.adHoc; input == nil || input.Object != kind || input.ActualDateRange != nil ||
		input.DateRange == nil || input.DateRange.StartDate != "2026-01-05" || input.DateRange.EndDate != "2026-01-05" ||
		len(input.Dimensions) != 1 || input.Dimensions[0].ColumnID != "memberId" || len(input.Measures) != 1 || input.Measures[0].ColumnID != "allocatedMinutes" {
		t.Fatalf("personal plan query lost its selection, measures or planned dates: %+v", input)
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, `{"name":"My planned time","display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusCreated)
	if data.chart.Query == nil || data.chart.Query.Object != kind || !strings.Contains(created.Body.String(), `"dateRange":`+dates) {
		t.Fatalf("saved chart lost its personal scope or planned range: %s", created.Body)
	}
	edited := sendPanoramaMetricRequest(t, server, http.MethodPut, chart, `{"name":"My plan","revision":1,"display":{"type":"table"},"query":`+query+`}`, testToken, http.StatusOK)
	if data.chart.Query.Object != kind || !strings.Contains(edited.Body.String(), `"revision":2`) {
		t.Fatalf("editing the chart changed its personal scope: %s", edited.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":query", `{}`, testToken, http.StatusOK)
	adHoc := sendPanoramaMetricRequest(t, server, http.MethodPost, drill, selected+`,"query":`+query+`}`, testToken, http.StatusOK)
	data.chart.Revision = 5
	saved := sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":drilldown", selected+`,"chartRevision":5}`, testToken, http.StatusOK)
	for _, response := range []*httptest.ResponseRecorder{adHoc, saved} {
		var page metricsquery.PanoramaMetricDrilldownPage
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
			t.Fatalf("invalid personal plan drilldown: %v %s", err, response.Body)
		}
		item, object := page.Items[0], page.Items[0].Object
		if object == nil || object.Kind != kind || object.ID != objectID ||
			object.MemberID != memberID || object.ParentRecordID != item.Record.ID || item.Record.ID != "parent-record" ||
			object.EstimatedMinutes == nil || *object.EstimatedMinutes != estimate || object.AllocatedMinutes == nil || *object.AllocatedMinutes != allocation ||
			object.PlannedStartDate != "2026-01-05" || object.PlannedDueDate != due || item.Contribution != allocation {
			t.Fatalf("personal plan drilldown lost identity or planned minutes: %s", response.Body)
		}
		for _, omitted := range []string{`"actualMinutes"`, `"entryCount"`, `"entries"`, `"nodeId"`, `"personalPlanRevision"`, `"taskShares"`, `"nodeRemainder"`} {
			if strings.Contains(response.Body.String(), omitted) {
				t.Fatalf("unexpected field %s in personal plan drilldown: %s", omitted, response.Body)
			}
		}
	}
}
