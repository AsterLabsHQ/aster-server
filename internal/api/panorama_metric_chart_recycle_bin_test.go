package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/platform/errs"
)

type panoramaMetricChartRecycleBinHTTPStore struct {
	panoramaMetricsHTTPStore
	query    viewscontract.RecordPageQuery
	revision int64
	calls    int
	page     viewscontract.MetricChartRecycleBinPage
	entry    viewscontract.MetricChartRecycleBinEntry
	err      error
}

func (s *panoramaMetricChartRecycleBinHTTPStore) PanoramaMetricChartRecycleBin(_ context.Context, actor viewscontract.Actor,
	viewID string, query viewscontract.RecordPageQuery,
) (viewscontract.MetricChartRecycleBinPage, error) {
	s.actor, s.viewID, s.query = viewsActorPrincipal(actor), viewID, query
	s.calls++
	return s.page, s.err
}

func (s *panoramaMetricChartRecycleBinHTTPStore) RestorePanoramaMetricChartFromRecycleBin(_ context.Context, actor viewscontract.Actor,
	viewID, chartID string, revision int64,
) (viewscontract.MetricChartRecycleBinEntry, error) {
	s.actor, s.viewID, s.chartID, s.revision = viewsActorPrincipal(actor), viewID, chartID, revision
	s.calls++
	return s.entry, s.err
}

func TestPanoramaMetricChartRecycleBinTransport(t *testing.T) {
	const charts = testPanoramaMetricView + "/charts"
	const list = charts + "/recycle-bin"
	const chartID = "019951e3-2c18-7000-8000-000000000001"
	const restore = charts + "/" + chartID + ":restore"
	const body = `{"revision":7}`
	data := &panoramaMetricChartRecycleBinHTTPStore{}
	server := testServer(t, data)

	for _, request := range []struct{ method, path, body string }{{http.MethodGet, list, ""}, {http.MethodPost, restore, body}} {
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, "", http.StatusUnauthorized)
		response := sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, oauthTestAccessToken, http.StatusForbidden)
		if !strings.Contains(response.Body.String(), `"code":"application_operation_forbidden"`) {
			t.Fatalf("recycle bin did not reject the application identity: %s", response.Body)
		}
	}
	for _, query := range []string{"limit=101", "limit=1&limit=2", "cursor=a&cursor=b", "other=1"} {
		sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?"+query, "", testToken, http.StatusBadRequest)
	}
	for _, body := range []string{`{}`, `{"revision":null}`, `{"revision":"7"}`, `{"revision":7,"revision":8}`, `{"revision":7,"name":"replacement"}`} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid restore body used the wrong code: %s", response.Body)
		}
	}
	response := sendPanoramaMetricRequest(t, server, http.MethodPost, restore, `{"revision":0}`, testToken, http.StatusBadRequest)
	if !strings.Contains(response.Body.String(), `"code":"invalid_revision"`) || data.calls != 0 {
		t.Fatalf("invalid requests reached storage or used the wrong error: %s", response.Body)
	}

	response = sendPanoramaMetricRequest(t, server, http.MethodGet, list, "", testToken, http.StatusOK)
	if response.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(response.Body.String()) != `{"items":[]}` ||
		data.query.Limit != 50 || data.calls != 1 || data.actor.MemberID != "member" || data.viewID != "portfolio" || data.chartID != "" {
		t.Fatalf("literal recycle bin route lost its scope, no-store or empty result: %s", response.Body)
	}
	deleted := viewscontract.MetricChartRecycleBinEntry{ID: chartID, Name: "Release metrics", Revision: 7,
		Owner:     viewscontract.MetricChartOwner{Kind: "panorama_view", ID: "portfolio"},
		DeletedAt: time.Date(2026, time.November, 28, 9, 30, 0, 0, time.UTC), DeletedByMemberID: "member"}
	data.page = viewscontract.MetricChartRecycleBinPage{Items: []viewscontract.MetricChartRecycleBinEntry{deleted}, NextCursor: "next"}
	response = sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?limit=14&cursor=before", "", testToken, http.StatusOK)
	var page viewscontract.MetricChartRecycleBinPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0] != deleted ||
		page.NextCursor != "next" || data.query != (viewscontract.RecordPageQuery{Limit: 14, Cursor: "before"}) {
		t.Fatalf("recycle bin paging or deletion metadata was lost: %v %s", err, response.Body)
	}
	data.entry = deleted
	data.entry.Revision++
	response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, http.StatusOK)
	var entry viewscontract.MetricChartRecycleBinEntry
	if err := json.Unmarshal(response.Body.Bytes(), &entry); err != nil || entry != data.entry || response.Header().Get("Cache-Control") != "no-store" ||
		data.chartID != chartID || data.viewID != "portfolio" || data.revision != deleted.Revision || strings.Contains(response.Body.String(), `"query"`) {
		t.Fatalf("restore lost its scope, revision or metadata projection: %v %s", err, response.Body)
	}
	for _, issue := range []errs.Error{
		{Status: http.StatusForbidden, Code: "space_admin_required"},
		{Status: http.StatusNotFound, Code: "metric_chart_not_found"},
		{Status: http.StatusConflict, Code: "stale_metric_chart_revision"},
		{Status: http.StatusConflict, Code: "metric_chart_limit"},
	} {
		data.err = &issue
		response = sendPanoramaMetricRequest(t, server, http.MethodPost, restore, body, testToken, issue.Status)
		if !strings.Contains(response.Body.String(), `"code":"`+issue.Code+`"`) {
			t.Fatalf("restore lost its domain error: %s", response.Body)
		}
	}
}
