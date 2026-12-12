package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	querymetrics "ones.local/backend/internal/app/query/metrics"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
)

const testProjectViewChartProjectID = "release"
const testProjectViewChartViewID = "delivery"
const testProjectViewChartsPath = "/open/v1/projects/" + testProjectViewChartProjectID + "/views/" + testProjectViewChartViewID + "/charts"

const projectViewChartTestReadRevision = "7272727272727272727272727272727272727272727272727272727272727272"

type projectViewChartsHTTPStore struct {
	panoramaMetricsHTTPStore
	projectID string
	calls     int
	page      viewscontract.MetricChartRecycleBinPage
	entry     viewscontract.MetricChartRecycleBinEntry
	revision  int64
	pageQuery viewscontract.RecordPageQuery
	drilldown querymetrics.ProjectViewMetricDrilldownInput
	readError error
}

func (s *projectViewChartsHTTPStore) captureProjectChart(actor testworld.Actor, projectID, viewID, chartID string) {
	s.projectID, s.viewID, s.chartID, s.actor = projectID, viewID, chartID, actor
	s.calls++
}

func (s *projectViewChartsHTTPStore) ProjectViewMetricCharts(ctx context.Context, actor viewscontract.Actor, projectID, viewID string) ([]viewscontract.MetricChart, error) {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, "")
	if s.readError != nil {
		return nil, s.readError
	}
	return s.PanoramaMetricCharts(ctx, actor, viewID)
}

func (s *projectViewChartsHTTPStore) ProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string) (viewscontract.MetricChart, error) {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, chartID)
	return s.PanoramaMetricChart(ctx, actor, viewID, chartID)
}

func (s *projectViewChartsHTTPStore) CreateProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, input viewscontract.MetricChartInput) (viewscontract.MetricChart, error) {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, "")
	chart, err := s.CreatePanoramaMetricChart(ctx, actor, viewID, input)
	if err == nil {
		chart.Owner = viewscontract.MetricChartOwner{Kind: "project_view", ID: viewID, ProjectID: projectID}
		s.chart = chart
	}
	return chart, err
}

func (s *projectViewChartsHTTPStore) UpdateProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string, input viewscontract.MetricChartInput) (viewscontract.MetricChart, error) {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, chartID)
	return s.UpdatePanoramaMetricChart(ctx, actor, viewID, chartID, input)
}

func (s *projectViewChartsHTTPStore) DeleteProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string, revision int64) error {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, chartID)
	s.revision = revision
	return s.DeletePanoramaMetricChart(ctx, actor, viewID, chartID, revision)
}

func (s *projectViewChartsHTTPStore) ProjectViewMetricChartRecycleBin(_ context.Context, actor viewscontract.Actor, projectID, viewID string, query viewscontract.RecordPageQuery) (viewscontract.MetricChartRecycleBinPage, error) {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, "")
	s.pageQuery = query
	return s.page, nil
}

func (s *projectViewChartsHTTPStore) RestoreProjectViewMetricChartFromRecycleBin(_ context.Context, actor viewscontract.Actor, projectID, viewID, chartID string, revision int64) (viewscontract.MetricChartRecycleBinEntry, error) {
	s.captureProjectChart(viewsActorPrincipal(actor), projectID, viewID, chartID)
	s.revision = revision
	return s.entry, nil
}

func (s *projectViewChartsHTTPStore) QueryProjectViewMetricChart(ctx context.Context, caller querymetrics.Caller, projectID, viewID, chartID string) (querymetrics.ProjectViewMetricResult, error) {
	s.captureProjectChart(metricsCallerPrincipal(caller), projectID, viewID, chartID)
	result, err := s.QueryPanoramaMetricChart(ctx, caller, viewID, chartID)
	return querymetrics.ProjectViewMetricResult{ViewRevision: projectViewChartTestReadRevision, ChartRevision: result.ChartRevision,
		Snapshot: result.Snapshot, Buckets: result.Buckets, Pivot: result.Pivot, PermissionFiltered: true}, err
}

func (s *projectViewChartsHTTPStore) DrilldownProjectViewMetricChart(_ context.Context, caller querymetrics.Caller, projectID, viewID, chartID string,
	input querymetrics.ProjectViewMetricDrilldownInput,
) (querymetrics.ProjectViewMetricDrilldownPage, error) {
	s.captureProjectChart(metricsCallerPrincipal(caller), projectID, viewID, chartID)
	s.drilldown = input
	return querymetrics.ProjectViewMetricDrilldownPage{Items: []querymetrics.PanoramaMetricDrilldownItem{}, ViewRevision: input.ViewRevision,
		ChartRevision: input.ChartRevision, PermissionFiltered: true}, nil
}

func TestProjectViewMetricChartTransport(t *testing.T) {
	data := &projectViewChartsHTTPStore{}
	server := testServer(t, data)
	const chartPath = testProjectViewChartsPath + "/" + testMetricChartID
	const chartInput = `{"name":"Review","query":` + testPanoramaCountQuery + `,"display":{"type":"table"}`
	const owner = `"owner":{"kind":"project_view","id":"delivery","projectId":"release"}`
	const drilldown = `{"measureId":"count","keys":[],"viewRevision":"` + projectViewChartTestReadRevision + `","chartRevision":2}`
	send := func(method, path, body, token string, status int) string {
		t.Helper()
		return sendPanoramaMetricRequest(t, server, method, path, body, token, status).Body.String()
	}
	assertScope := func(app bool, chartID string) {
		t.Helper()
		if data.projectID != testProjectViewChartProjectID || data.viewID != testProjectViewChartViewID || data.chartID != chartID || data.actor.IsApplication() != app {
			t.Fatalf("project chart endpoint lost caller or owner scope: %+v", data)
		}
	}
	if body := send(http.MethodGet, testProjectViewChartsPath, "", testToken, http.StatusOK); strings.TrimSpace(body) != `{"items":[]}` {
		t.Fatalf("empty project chart list did not serialize as an array: %s", body)
	}
	assertScope(false, "")
	before := data.calls
	for _, invalid := range []struct{ method, path, body string }{
		{http.MethodPost, testProjectViewChartsPath, `{"name":"Review","query":` + testPanoramaCountQuery + `}`},
		{http.MethodPut, chartPath, chartInput + `}`},
		{http.MethodDelete, chartPath + "?revision=1&revision=2", ""},
		{http.MethodPost, chartPath + ":query", `{"search":"override"}`},
		{http.MethodPost, chartPath + ":drilldown", `{"measureId":"count","keys":[],"viewRevision":7}`},
		{http.MethodPost, chartPath + ":restore", `{"revision":0}`},
		{http.MethodGet, testProjectViewChartsPath + "/invalid-id", ""},
	} {
		send(invalid.method, invalid.path, invalid.body, testToken, http.StatusBadRequest)
	}
	if data.calls != before {
		t.Fatal("invalid project chart request reached storage")
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, testProjectViewChartsPath, chartInput+`}`, testToken, http.StatusCreated)
	if !strings.Contains(created.Body.String(), owner) || created.Header().Get("Location") != chartPath {
		t.Fatalf("project chart lost its owner or canonical location: %s", created.Body)
	}
	assertScope(false, "")
	updated := send(http.MethodPut, chartPath, chartInput+`,"revision":1}`, testToken, http.StatusOK)
	if !strings.Contains(updated, `"revision":2`) || !strings.Contains(updated, `"display":{"type":"table"}`) || !strings.Contains(updated, `"query"`) {
		t.Fatalf("editor chart metadata lost its revision or settings: %s", updated)
	}
	assertScope(false, testMetricChartID)

	data.chart.Query = nil
	for _, route := range []struct{ path, body, result string }{
		{testProjectViewChartsPath, "", `"display":{"type":"table"}`},
		{chartPath, "", owner},
		{chartPath + ":query", "", `"permissionFiltered":true`},
		{chartPath + ":drilldown", drilldown, `"permissionFiltered":true`},
	} {
		method, id := http.MethodGet, testMetricChartID
		if route.path == testProjectViewChartsPath {
			id = ""
		}
		if strings.Contains(route.path, ":") {
			method = http.MethodPost
		}
		body := send(method, route.path, route.body, oauthTestAccessToken, http.StatusOK)
		if !strings.Contains(body, route.result) || strings.Contains(body, `"query"`) {
			t.Fatalf("authorized application response lost safe metadata or exposed its query: %s", body)
		}
		assertScope(true, id)
	}
	if data.drilldown.ChartRevision != 2 || data.drilldown.ViewRevision != projectViewChartTestReadRevision || data.drilldown.Query != nil || data.drilldown.Keys == nil {
		t.Fatalf("saved project drilldown lost its exact input: %+v", data.drilldown)
	}
	data.readError = &errs.Error{Code: "view_not_found", Status: http.StatusNotFound}
	if body := send(http.MethodGet, testProjectViewChartsPath, "", oauthTestAccessToken, http.StatusNotFound); !strings.Contains(body, `"view_not_found"`) {
		t.Fatalf("inaccessible view response was changed: %s", body)
	}
	before = data.calls
	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, testProjectViewChartsPath, chartInput + `}`},
		{http.MethodPut, chartPath, chartInput + `,"revision":2}`},
		{http.MethodDelete, chartPath + "?revision=2", ""},
		{http.MethodGet, testProjectViewChartsPath + "/recycle-bin", ""},
		{http.MethodPost, chartPath + ":restore", `{"revision":3}`},
	} {
		body := send(route.method, route.path, route.body, oauthTestAccessToken, http.StatusForbidden)
		if !strings.Contains(body, `"application_operation_forbidden"`) {
			t.Fatalf("member-only chart operation returned an unexpected error: %s", body)
		}
	}
	if data.calls != before {
		t.Fatal("application chart mutation or recycle bin access reached storage")
	}
	if body := send(http.MethodDelete, chartPath+"?revision=2", "", testToken, http.StatusNoContent); body != "" || data.revision != 2 {
		t.Fatalf("project chart deletion lost the revision or returned a body: %s", body)
	}
	assertScope(false, testMetricChartID)
	deleted := viewscontract.MetricChartRecycleBinEntry{ID: testMetricChartID, Name: "Review", Revision: 3,
		Owner:     viewscontract.MetricChartOwner{Kind: "project_view", ID: testProjectViewChartViewID, ProjectID: testProjectViewChartProjectID},
		DeletedAt: time.Date(2026, time.November, 28, 9, 30, 0, 0, time.UTC)}
	data.page = viewscontract.MetricChartRecycleBinPage{Items: []viewscontract.MetricChartRecycleBinEntry{deleted}, NextCursor: "next"}
	bin := send(http.MethodGet, testProjectViewChartsPath+"/recycle-bin?limit=3&cursor=before", "", testToken, http.StatusOK)
	if !strings.Contains(bin, owner) || !strings.Contains(bin, `"nextCursor":"next"`) || data.pageQuery != (viewscontract.RecordPageQuery{Limit: 3, Cursor: "before"}) {
		t.Fatalf("project chart recycle bin lost details or scope: %s", bin)
	}
	assertScope(false, "")
	data.entry = deleted
	data.entry.Revision++
	restored := send(http.MethodPost, chartPath+":restore", `{"revision":3}`, testToken, http.StatusOK)
	if !strings.Contains(restored, owner) || !strings.Contains(restored, `"revision":4`) || data.revision != 3 {
		t.Fatalf("project chart restore lost its owner or revision: %s", restored)
	}
	assertScope(false, testMetricChartID)
}
