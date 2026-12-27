package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const metricBoardsPath = "/open/v1/metric-boards/"

const testMetricBoardID = "019951e3-2c18-7000-8000-000000000021"

const testMetricBoardPath = metricBoardsPath + testMetricBoardID

const testMetricBoardChartsPath = testMetricBoardPath + "/charts"

const testMetricBoardChartPath = testMetricBoardChartsPath + "/" + testMetricChartID

const testMetricBoardSourceRevision = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type metricBoardHTTPStore struct {
	panoramaMetricsHTTPStore
	scope         viewsmodel.MetricBoardScope
	boardID       string
	boardInput    viewsmodel.MetricBoardInput
	boardChart    viewsmodel.MetricBoardChartInput
	drilldown     metricsquery.MetricBoardChartDrilldownInput
	boardRevision int64
	calls         int
}

func (s *metricBoardHTTPStore) captureBoardRequest(actor testworld.Actor, boardID, chartID string) {
	s.actor, s.boardID, s.chartID = actor, boardID, chartID
	s.calls++
}

func (s *metricBoardHTTPStore) MetricBoards(_ context.Context, actor viewsmodel.Actor, scope viewsmodel.MetricBoardScope) ([]viewsmodel.MetricBoard, error) {
	s.captureBoardRequest(viewsActorPrincipal(actor), "", "")
	s.scope = scope
	return nil, nil
}

func (s *metricBoardHTTPStore) MetricBoard(_ context.Context, actor viewsmodel.Actor, boardID string) (viewsmodel.MetricBoard, error) {
	s.captureBoardRequest(viewsActorPrincipal(actor), boardID, "")
	return viewsmodel.MetricBoard{MetricBoardScope: viewsmodel.MetricBoardScope{SpaceID: "business", ProjectID: "delivery"},
		ID: boardID, Name: "Review", AccessMode: "project", Revision: 4}, nil
}

func (s *metricBoardHTTPStore) CreateMetricBoard(_ context.Context, actor viewsmodel.Actor, scope viewsmodel.MetricBoardScope,
	input viewsmodel.MetricBoardInput,
) (viewsmodel.MetricBoard, error) {
	s.captureBoardRequest(viewsActorPrincipal(actor), "", "")
	s.scope, s.boardInput = scope, input
	return viewsmodel.MetricBoard{MetricBoardScope: scope, ID: testMetricBoardID, Name: input.Name, Filters: input.Filters,
		Revision: 1, AccessMode: "space", CanEdit: true, CanDelete: true, CanManageAccess: true}, nil
}

func (s *metricBoardHTTPStore) UpdateMetricBoardAccess(_ context.Context, actor viewsmodel.Actor, boardID string,
	input viewsmodel.ViewAccessInput,
) (viewsmodel.ViewAccessInput, error) {
	s.captureBoardRequest(viewsActorPrincipal(actor), boardID, "")
	s.boardRevision = input.Revision
	input.Revision++
	return input, nil
}

func (s *metricBoardHTTPStore) MetricBoardChartRecycleBin(_ context.Context, actor viewsmodel.Actor, boardID string,
	input viewsmodel.RecordPageQuery,
) (viewsmodel.MetricChartRecycleBinPage, error) {
	s.captureBoardRequest(viewsActorPrincipal(actor), boardID, "")
	return viewsmodel.MetricChartRecycleBinPage{NextCursor: input.Cursor}, nil
}

func (s *metricBoardHTTPStore) CreateMetricBoardChart(_ context.Context, actor viewsmodel.Actor, boardID string,
	input viewsmodel.MetricBoardChartInput,
) (viewsmodel.MetricBoardChart, error) {
	s.captureBoardRequest(viewsActorPrincipal(actor), boardID, "")
	s.boardChart = input
	return viewsmodel.MetricBoardChart{MetricChart: viewsmodel.MetricChart{ID: testMetricChartID, Name: input.Name,
		Owner: viewsmodel.MetricChartOwner{Kind: "metric_board", ID: boardID}, Revision: 1, Available: true,
		Query: &input.Query, Display: &input.Display}, Source: &input.Source, Layout: input.Layout}, nil
}

func (s *metricBoardHTTPStore) QueryMetricBoardChart(_ context.Context, caller metricsquery.Caller, boardID, chartID string) (metricsquery.MetricBoardChartResult, error) {
	s.captureBoardRequest(metricsCallerPrincipal(caller), boardID, chartID)
	return metricsquery.MetricBoardChartResult{BoardRevision: 4, ChartRevision: 1, SourceRevision: testMetricBoardSourceRevision, PermissionFiltered: true,
		Buckets: samplePanoramaMetricResult().Buckets}, nil
}

func (s *metricBoardHTTPStore) DrilldownMetricBoardChart(_ context.Context, caller metricsquery.Caller, boardID, chartID string,
	input metricsquery.MetricBoardChartDrilldownInput,
) (metricsquery.MetricBoardChartDrilldownPage, error) {
	s.captureBoardRequest(metricsCallerPrincipal(caller), boardID, chartID)
	s.drilldown = input
	if input.SourceRevision != testMetricBoardSourceRevision {
		return metricsquery.MetricBoardChartDrilldownPage{}, errs.Conflict("stale_metric_board_source", "")
	}
	return metricsquery.MetricBoardChartDrilldownPage{BoardRevision: input.BoardRevision, ChartRevision: input.ChartRevision,
		SourceRevision: input.SourceRevision, Items: []metricsquery.PanoramaMetricDrilldownItem{}, PermissionFiltered: true}, nil
}

func TestMetricBoardRoutesAndStrictBodies(t *testing.T) {
	data := &metricBoardHTTPStore{}
	server := testServer(t, data)
	const project = "/open/v1/projects/delivery/metric-boards"
	const space = "/open/v1/spaces/business/metric-boards"
	const chartFields = `{"name":"Review","query":` + testPanoramaCountQuery + `,"display":{"type":"table"}`
	const query = testMetricBoardChartPath + ":query"
	const drill = testMetricBoardChartPath + ":drilldown"
	const access = testMetricBoardPath + "/access"
	const drillInput = `{"measureId":"count","keys":[],"boardRevision":4,"chartRevision":1`
	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, metricBoardsPath + strings.ToUpper(testMetricBoardID), ""},
		{http.MethodPut, testMetricBoardPath, `{"name":"Review","revision":1,"access":{"mode":"project","grants":[]}}`},
		{http.MethodPost, project, `{"name":"Review","projectId":"elsewhere"}`},
		{http.MethodPost, project, `{"name":"Review","access":{"mode":"space","grants":[]}}`},
		{http.MethodPost, space, `{"name":"Review","filters":{"workItemTypes":[{"typeId":"issue"}]}}`},
		{http.MethodPut, access, `{"mode":"space","grants":[],"groupGrants":[]}`},
		{http.MethodPut, access, `{"mode":"space","grants":[],"revision":2}`},
		{http.MethodDelete, testMetricBoardPath + "?revision=1&revision=2", ""},
		{http.MethodPost, testMetricBoardChartsPath, chartFields + `}`},
		{http.MethodPost, testMetricBoardChartsPath, chartFields + `,"source":{"kind":"project","projectId":"delivery","viewId":"unused"}}`},
		{http.MethodPost, testMetricBoardChartsPath, chartFields + `,"source":{"kind":"cross_project","sources":[]}}`},
		{http.MethodPost, testMetricBoardChartsPath, chartFields + `,"source":{"kind":"panorama_view","viewId":"overview"},"layout":[]}`},
		{http.MethodPost, query, `{"search":"override"}`},
		{http.MethodPost, drill, `{"measureId":"count","keys":[],"viewRevision":4,"chartRevision":1}`},
		{http.MethodPost, drill, `{"measureId":"count","keys":[],"boardRevision":4,"sourceRevision":"` + testMetricBoardSourceRevision + `"}`},
		{http.MethodPost, drill, drillInput + `}`},
		{http.MethodPost, drill, drillInput + `,"sourceRevision":null}`},
		{http.MethodPost, drill, drillInput + `,"sourceRevision":"short"}`},
		{http.MethodPost, drill, drillInput + `,"sourceRevision":"` + testMetricBoardSourceRevision[:42] + `+"}`},
		{http.MethodPost, drill, drillInput + `,"sourceRevision":"` + testMetricBoardSourceRevision[:42] + `B"}`},
	} {
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, testToken, http.StatusBadRequest)
	}
	if data.calls != 0 {
		t.Fatal("invalid board requests reached the store")
	}

	send := func(method, path, body, token string, status int) string {
		t.Helper()
		return sendPanoramaMetricRequest(t, server, method, path, body, token, status).Body.String()
	}
	if body := send(http.MethodGet, project, "", oauthTestAccessToken, http.StatusOK); strings.TrimSpace(body) != `{"items":[]}` ||
		data.scope != (viewsmodel.MetricBoardScope{ProjectID: "delivery"}) || !data.actor.IsApplication() {
		t.Fatalf("project board listing lost its owner, app identity, or empty items: %s", body)
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, space,
		`{"name":"Review","access":{"mode":"space","grants":[]},"filters":{"createdFrom":"2026-10-20T08:00:00+08:00","assigneeMemberIds":["member"],"workItemTypes":[{"projectId":"delivery","typeId":"issue"}]}}`,
		testToken, http.StatusCreated)
	if created.Header().Get("Location") != testMetricBoardPath || data.scope != (viewsmodel.MetricBoardScope{SpaceID: "business"}) ||
		data.boardInput.Access == nil || data.boardInput.Access.Mode != "space" || data.boardInput.Filters.CreatedFrom == nil ||
		len(data.boardInput.Filters.WorkItemTypes) != 1 || !slices.Equal(data.boardInput.Filters.AssigneeMemberIDs, []string{"member"}) {
		t.Fatalf("board creation lost filter/scope data or canonical location: %s", created.Body)
	}
	if body := send(http.MethodGet, testMetricBoardPath, "", oauthTestAccessToken, http.StatusOK); !strings.Contains(body, `"projectId":"delivery"`) ||
		strings.Contains(body, `"filters"`) {
		t.Fatalf("application board detail lost the authorized scope projection: %s", body)
	}
	if body := send(http.MethodPut, access, `{"mode":"space","grants":[],"groupGrants":[],"revision":2}`, testToken, http.StatusOK); data.boardRevision != 2 ||
		!strings.Contains(body, `"revision":3`) {
		t.Fatalf("board sharing lost current access revision: %s", body)
	}

	const layout = `{"height":3,"config":{"markers":[null,"label"]}}`
	chart := sendPanoramaMetricRequest(t, server, http.MethodPost, testMetricBoardChartsPath,
		chartFields+`,"source":{"kind":"project_view","projectId":"delivery","viewId":"review"},"layout":`+layout+`}`, testToken, http.StatusCreated)
	if chart.Header().Get("Location") != testMetricBoardChartPath || data.boardID != testMetricBoardID ||
		data.boardChart.Source.ViewID != "review" || !json.Valid(data.boardChart.Layout) || !strings.Contains(chart.Body.String(), `"kind":"metric_board"`) {
		t.Fatalf("chart creation lost source, layout, or canonical location: %s", chart.Body)
	}
	for _, path := range []string{query, drill} {
		body := ""
		if path == drill {
			body = drillInput + `,"sourceRevision":"` + testMetricBoardSourceRevision + `","limit":1,"cursor":"anchor"}`
		}
		result := send(http.MethodPost, path, body, oauthTestAccessToken, http.StatusOK)
		if !strings.Contains(result, `"boardRevision":4`) || !strings.Contains(result, `"chartRevision":1`) ||
			!strings.Contains(result, `"permissionFiltered":true`) || strings.Contains(result, `"viewRevision"`) ||
			!data.actor.IsApplication() || data.boardID != testMetricBoardID || data.chartID != testMetricChartID {
			t.Fatalf("application chart read lost scope, ACL marker or its revisions: %s", result)
		}
		if !strings.Contains(result, `"sourceRevision":"`+testMetricBoardSourceRevision+`"`) {
			t.Fatalf("board result omitted its opaque source revision: %s", result)
		}
	}
	if data.drilldown.Keys == nil || data.drilldown.Limit != 1 || data.drilldown.Cursor != "anchor" ||
		data.drilldown.SourceRevision != testMetricBoardSourceRevision {
		t.Fatalf("saved board drilldown lost its exact input: %+v", data.drilldown)
	}
	stale := send(http.MethodPost, drill, drillInput+`,"sourceRevision":"E`+testMetricBoardSourceRevision[1:]+`"}`,
		testToken, http.StatusConflict)
	if !strings.Contains(stale, `"stale_metric_board_source"`) || data.drilldown.Cursor != "" {
		t.Fatalf("stale first-page request lost its source error: %s", stale)
	}
	const chartBin = testMetricBoardChartsPath + "/recycle-bin"
	if body := send(http.MethodGet, chartBin+"?limit=1&cursor=anchor", "", testToken, http.StatusOK); !strings.Contains(body, `"items":[]`) ||
		!strings.Contains(body, `"nextCursor":"anchor"`) {
		t.Fatalf("chart recycle bin lost its empty page or cursor: %s", body)
	}
	before := data.calls
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, space}, {http.MethodPost, project}, {http.MethodGet, project + "/recycle-bin"},
		{http.MethodGet, access}, {http.MethodPut, testMetricBoardPath}, {http.MethodDelete, testMetricBoardPath + "?revision=1"},
		{http.MethodPost, testMetricBoardPath + ":restore"}, {http.MethodGet, chartBin},
		{http.MethodPost, testMetricBoardChartsPath}, {http.MethodPost, testMetricBoardChartPath + ":restore"},
	} {
		if body := send(request.method, request.path, "", oauthTestAccessToken, http.StatusForbidden); !strings.Contains(body, `"application_operation_forbidden"`) {
			t.Fatalf("member-only board request returned an unexpected error: %s", body)
		}
	}
	if data.calls != before {
		t.Fatal("member-only board operation reached storage as an application")
	}
}

func TestMetricBoardOpenAPIScopes(t *testing.T) {
	var document struct {
		Paths      map[string]map[string]yaml.Node
		Components struct {
			Schemas map[string]struct {
				Required []string
			}
		}
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &document); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MetricBoardChartResult", "MetricBoardChartDrilldownInput", "MetricBoardChartDrilldownPage"} {
		if !slices.Contains(document.Components.Schemas[name].Required, "sourceRevision") {
			t.Errorf("source revision is missing from required fields in %s", name)
		}
	}
	const root = "/open/v1/metric-boards/{boardId}"
	for path, operations := range document.Paths {
		if !strings.Contains(path, "/metric-boards") {
			continue
		}
		for method, node := range operations {
			if method == "parameters" {
				continue
			}
			var operation struct{ Security []map[string][]string }
			if err := node.Decode(&operation); err != nil {
				t.Fatal(err)
			}
			app := false
			for _, scheme := range operation.Security {
				if scopes, present := scheme["applicationOAuth"]; present {
					app = true
					if !slices.Equal(scopes, []string{"work_items:read"}) {
						t.Errorf("wrong application scopes for %s %s: %v", method, path, scopes)
					}
				}
			}
			wantApp := method == "get" && (path == "/open/v1/projects/{projectId}/metric-boards" || path == root ||
				path == root+"/charts" || path == root+"/charts/{chartId}") ||
				method == "post" && (path == root+"/charts/{chartId}:query" || path == root+"/charts/{chartId}:drilldown")
			if app != wantApp {
				t.Errorf("unexpected application scope on %s %s", method, path)
			}
		}
	}
}
