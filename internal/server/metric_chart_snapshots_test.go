package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

const metricChartSnapshotsPath = "/open/v1/metric-chart-snapshots"

const testMetricChartSnapshotID = "019951e3-2c18-7000-8000-000000000051"

type metricChartSnapshotsHTTPStore struct {
	panoramaMetricsHTTPStore
	ref       notificationmodel.MetricChartRef
	revision  int64
	snapshot  string
	calls     int
	history   []metricsquery.MetricChartSnapshot
	result    viewsmodel.MetricChartSnapshot
	readError *errs.Error
}

func (s *metricChartSnapshotsHTTPStore) RefreshMetricChartSnapshot(_ context.Context, actor viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.MetricChartSnapshot, error) {
	s.calls++
	s.actor, s.ref, s.revision = viewsActorPrincipal(actor), input.Chart, input.ChartRevision
	if input.ChartRevision != s.result.ChartRevision {
		return viewsmodel.MetricChartSnapshot{}, &errs.Error{Code: "stale_metric_chart_revision", Status: http.StatusConflict}
	}
	return s.result, nil
}

func (s *metricChartSnapshotsHTTPStore) MetricChartSnapshotHistory(_ context.Context, caller metricsquery.Caller, chart metricsquery.MetricChartRef) ([]metricsquery.MetricChartSnapshot, error) {
	s.calls++
	s.actor, s.ref = metricsCallerPrincipal(caller), chart
	return s.history, nil
}

func (s *metricChartSnapshotsHTTPStore) MetricChartSnapshot(_ context.Context, caller metricsquery.Caller, id string) (metricsquery.MetricChartSnapshot, error) {
	s.calls++
	s.actor, s.snapshot = metricsCallerPrincipal(caller), id
	if s.readError != nil {
		return metricsquery.MetricChartSnapshot{}, metricsTestErr(s.readError)
	}
	out := metricsquery.MetricChartSnapshot{
		MetricChartSnapshotSummary: s.result.MetricChartSnapshotSummary,
		Chart:                      s.result.Chart,
		Available:                  s.result.Available,
	}
	if s.result.Result != nil {
		out.Result = &metricsquery.MetricChartSnapshotResult{
			Buckets: samplePanoramaMetricResult().Buckets,
			Display: metricsquery.MetricChartDisplay{Type: s.result.Result.Display.Type},
		}
	}
	return out, nil
}

func TestMetricChartSnapshotTransport(t *testing.T) {
	const refresh = metricChartSnapshotsPath + ":refresh"
	const history = metricChartSnapshotsPath + ":history"
	const get = metricChartSnapshotsPath + "/" + testMetricChartSnapshotID
	const chart = `"chart":{"kind":"project_view","chartId":"` + testMetricChartID + `","projectId":"delivery","viewId":"release"}`
	const refOnly = `{` + chart + `}`
	const capture = `{` + chart + `,"chartRevision":4}`
	ref := notificationmodel.MetricChartRef{Kind: "project_view", ChartID: testMetricChartID, ProjectID: "delivery", ViewID: "release"}
	summary := notificationmodel.MetricChartSnapshotSummary{ID: testMetricChartSnapshotID, ChartRevision: 4, CapturedAt: time.Date(2026, 11, 24, 8, 0, 0, 0, time.UTC)}
	count, total := "1", "9007199254740993.01"
	data := &metricChartSnapshotsHTTPStore{result: viewsmodel.MetricChartSnapshot{
		MetricChartSnapshotSummary: summary, Chart: ref, Available: true,
		Result: &viewsmodel.MetricChartSnapshotResult{
			Buckets: []viewsmodel.PanoramaMetricBucket{{Keys: []*string{}, RowCount: 1, Values: map[string]*string{"count": &count, "effort": &total, "missing": nil}}},
			Display: viewsmodel.MetricChartDisplay{Type: "table"},
		},
	}}
	server := testServer(t, data)
	send := func(method, path, body, token string, status int) string {
		t.Helper()
		return sendPanoramaMetricRequest(t, server, method, path, body, token, status).Body.String()
	}
	send(http.MethodGet, get, "", "", http.StatusUnauthorized)
	if body := send(http.MethodPost, refresh, capture, oauthTestAccessToken, http.StatusForbidden); !strings.Contains(body, `"code":"application_operation_forbidden"`) {
		t.Fatalf("refresh returned the wrong application access error: %s", body)
	}
	for _, invalid := range []string{
		`{}`, `{"chart":null}`, `{"Chart":{}}`, `{` + chart + `,"chart":{}}`, capture,
		`{"chart":{"kind":"project_view","chartId":"` + testMetricChartID + `","viewId":"release"}}`,
		`{"chart":{"kind":"panorama_view","chartId":"` + testMetricChartID + `","viewId":"release","projectId":""}}`,
		`{"chart":{"kind":"panorama_view","chartId":"` + testMetricChartID + `","viewId":"release","ViewId":"other"}}`,
		`{"chart":{"kind":"metric_board","chartId":"` + testMetricChartID + `","boardId":"board"}}`,
		`{"chart":{"kind":"work_item_type_detail","chartId":"` + testMetricChartID + `","recordId":"legacy-record","projectId":"delivery"}}`,
		`{"chart":{"kind":"panorama_view","chartId":"chart","viewId":"release"}}`,
		`{"chart":{"kind":"project","chartId":"` + testMetricChartID + `","projectId":"delivery"}}`,
	} {
		if body := send(http.MethodPost, history, invalid, testToken, http.StatusBadRequest); !strings.Contains(body, `"code":"invalid_json"`) {
			t.Fatalf("invalid chart reference returned the wrong error for %s: %s", invalid, body)
		}
	}
	for _, invalid := range []string{refOnly, `{` + chart + `,"chartRevision":0}`, `{` + chart + `,"chartRevision":null}`, `{` + chart + `,"chartRevision":1.5}`} {
		send(http.MethodPost, refresh, invalid, testToken, http.StatusBadRequest)
	}
	send(http.MethodGet, metricChartSnapshotsPath+"/old-snapshot", "", testToken, http.StatusBadRequest)
	send(http.MethodGet, metricChartSnapshotsPath+"/"+strings.ToUpper(testMetricChartSnapshotID), "", testToken, http.StatusBadRequest)
	send(http.MethodGet, get+"?viewId=other", "", testToken, http.StatusBadRequest)
	send(http.MethodPost, history+"?chartId="+testMetricChartID, refOnly, testToken, http.StatusBadRequest)
	if data.calls != 0 {
		t.Fatalf("invalid or unauthorized inputs reached storage %d times", data.calls)
	}

	for _, tc := range []struct {
		body string
		ref  notificationmodel.MetricChartRef
	}{
		{refOnly, ref},
		{`{"chart":{"kind":"panorama_view","chartId":"` + testMetricChartID + `","viewId":"portfolio"}}`,
			notificationmodel.MetricChartRef{Kind: "panorama_view", ChartID: testMetricChartID, ViewID: "portfolio"}},
		{`{"chart":{"kind":"metric_board","chartId":"` + testMetricChartID + `","boardId":"` + testMetricBoardID + `"}}`,
			notificationmodel.MetricChartRef{Kind: "metric_board", ChartID: testMetricChartID, BoardID: testMetricBoardID}},
		{`{"chart":{"kind":"work_item_type_detail","chartId":"` + testMetricChartID + `","projectId":"delivery","recordId":"` + testDetailChartRecordID + `"}}`,
			notificationmodel.MetricChartRef{Kind: "work_item_type_detail", ChartID: testMetricChartID, ProjectID: "delivery", RecordID: testDetailChartRecordID}},
	} {
		if body := send(http.MethodPost, history, tc.body, oauthTestAccessToken, http.StatusOK); strings.TrimSpace(body) != `{"items":[]}` ||
			!data.actor.IsApplication() || data.ref != tc.ref {
			t.Fatalf("history did not preserve the scoped chart reference: %+v %s", data.ref, body)
		}
	}
	if body := send(http.MethodPost, refresh, `{`+chart+`,"chartRevision":3}`, testToken, http.StatusConflict); !strings.Contains(body, `"code":"stale_metric_chart_revision"`) {
		t.Fatalf("refresh lost the revision conflict: %s", body)
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, refresh, capture, testToken, http.StatusCreated)
	if created.Header().Get("Location") != get || data.ref != ref || data.revision != 4 || data.actor.IsApplication() || data.actor.MemberID == "" ||
		!strings.Contains(created.Body.String(), `"capturedAt":"2026-11-24T08:00:00Z"`) ||
		!strings.Contains(created.Body.String(), `"result":{"buckets":[`) {
		t.Fatalf("refresh lost the capture or location: %q %s", created.Header().Get("Location"), created.Body)
	}
	data.history = []metricsquery.MetricChartSnapshot{{MetricChartSnapshotSummary: summary, Chart: ref, Available: true}}
	if body := send(http.MethodPost, history, refOnly, testToken, http.StatusOK); !strings.Contains(body, `"id":"`+testMetricChartSnapshotID+`"`) ||
		strings.Contains(body, `"result"`) {
		t.Fatalf("history lost metadata or exposed a result: %s", body)
	}
	if body := send(http.MethodGet, get, "", oauthTestAccessToken, http.StatusOK); data.snapshot != testMetricChartSnapshotID ||
		!data.actor.IsApplication() || !strings.Contains(body, `"available":true`) ||
		!strings.Contains(body, `"display":{"type":"table"}`) {
		t.Fatalf("snapshot did not return the authorized capture: %s", body)
	}
	data.result.Available, data.result.Result = false, nil
	if body := send(http.MethodGet, get, "", testToken, http.StatusOK); !strings.Contains(body, `"available":false`) ||
		strings.Contains(body, `"result"`) {
		t.Fatalf("unavailable snapshot exposed its payload: %s", body)
	}
	data.readError = &errs.Error{Code: "insufficient_scope", Status: http.StatusForbidden}
	denied := sendPanoramaMetricRequest(t, server, http.MethodGet, get, "", oauthTestAccessToken, http.StatusForbidden)
	if denied.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope"` || !strings.Contains(denied.Body.String(), `"code":"insufficient_scope"`) {
		t.Fatalf("snapshot lost the application authorization error: %s", denied.Body)
	}
}

func TestMetricChartSnapshotOpenAPI(t *testing.T) {
	var document struct {
		Paths      map[string]map[string]yaml.Node
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]yaml.Node
			}
		}
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &document); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		suffix, method, status string
		app                    bool
	}{
		{":refresh", "post", "201", false},
		{":history", "post", "200", true},
		{"/{snapshotId}", "get", "200", true},
	} {
		path := metricChartSnapshotsPath + route.suffix
		node := document.Paths[path][route.method]
		var operation struct {
			Security  []map[string][]string
			Responses map[string]yaml.Node
		}
		if err := node.Decode(&operation); err != nil {
			t.Fatal(err)
		}
		application := false
		for _, security := range operation.Security {
			if scopes, present := security["applicationOAuth"]; present {
				application = true
				if !slices.Equal(scopes, []string{"work_items:read"}) {
					t.Errorf("wrong application scope on %s: %v", path, scopes)
				}
			}
		}
		if _, ok := operation.Responses[route.status]; !ok || application != route.app {
			t.Errorf("snapshot route has incorrect response or access contract on %s", path)
		}
	}
	schemas := document.Components.Schemas
	for _, name := range []string{"MetricChart", "MetricBoardChart"} {
		if !slices.Contains(schemas[name].Required, "updateMode") {
			t.Errorf("%s must require updateMode", name)
		}
	}
	for _, name := range []string{"PanoramaMetricResult", "MetricBoardChartResult", "RecordDetailMetricChartResult"} {
		if _, present := schemas[name].Properties["snapshot"]; !present {
			t.Errorf("%s must allow a saved snapshot summary", name)
		}
	}
}
