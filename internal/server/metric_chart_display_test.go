package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
)

func TestMetricChartDisplayTransport(t *testing.T) {
	data := &panoramaMetricsHTTPStore{}
	server := testServer(t, data)
	const charts = testPanoramaMetricView + "/charts"
	const chart = charts + "/" + testMetricChartID
	const settings = `{"name":"Delivery","query":{"dimensions":[{"kind":"project"},{"kind":"column","columnId":"stage"}],"measures":[` + testPanoramaCountMeasure + `]},"display":`
	for _, display := range []string{
		`null`, `[]`, `{}`, `{"type":"pie"}`, `{"Type":"table"}`, `{"type":"table","type":"line"}`,
		`{"type":"table","owner":"unrecognized"}`, `{"type":"table","dimensions":[null]}`,
		`{"type":"table","dimensions":[0,0]}`, `{"type":"table","dimensions":[-1]}`, `{"type":"table","dimensions":[4]}`,
		`{"type":"table","dimensions":[0.5]}`, `{"type":"table","measureIds":["count", "count"]}`,
		`{"type":"table","measureIds":[null]}`, `{"type":"table","showValues":"true"}`,
		`{"type":"table","topN":0}`, `{"type":"table","topN":201}`, `{"type":"table","showValues":null}`,
		`{"type":"table","sort":{"direction":"asc"}}`, `{"type":"table","sort":{"direction":"asc","dimension":0,"measureId":"count"}}`,
		`{"type":"table","sort":{"direction":"down","dimension":0}}`, `{"type":"table","sort":{"direction":"asc","dimension":null}}`,
		`{"type":"table","sort":{"direction":"asc","Dimension":0}}`, `{"type":"indicator","topN":1}`,
		`{"type":"table","pivot":{"rowDimensions":[0],"columnDimensions":[1]}}`, `{"type":"pivot"}`,
		`{"type":"pivot","pivot":{"rowDimensions":[0]}}`, `{"type":"pivot","pivot":{"rowDimensions":[0],"columnDimensions":[]}}`,
		`{"type":"pivot","pivot":{"rowDimensions":[0],"columnDimensions":[null]}}`,
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, settings+display+`}`, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"invalid_json"`) || data.chart.ID != "" {
			t.Fatalf("invalid chart display reached storage or returned the wrong error: %s %s", display, response.Body)
		}
	}
	const display = `{"type":"pivot","dimensions":[1,0],"measureIds":["count"],"sort":{"dimension":0,"direction":"asc"},"topN":20,"showValues":true,"pivot":{"rowDimensions":[1],"columnDimensions":[0]}}`
	for _, invalidMode := range []string{`"updateMode":"manual"`, `"updateMode":""`, `"updateMode":null`, `"UpdateMode":"snapshot"`, `"updateMode":"live","updateMode":"snapshot"`} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, charts, settings+display+","+invalidMode+`}`, testToken, http.StatusBadRequest)
	}
	if data.chart.ID != "" {
		t.Fatal("invalid update mode reached chart storage")
	}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, charts, settings+display+`}`, testToken, http.StatusCreated)
	if data.chart.Display == nil || data.chart.Display.Pivot == nil || data.chart.Display.Sort == nil || data.chart.Display.Sort.Dimension == nil ||
		!slices.Equal(data.chart.Display.Dimensions, []int{1, 0}) || *data.chart.Display.Sort.Dimension != 0 || data.chart.Display.TopN != 20 || !data.chart.Display.ShowValues ||
		!strings.Contains(created.Body.String(), `"rowDimensions":[1],"columnDimensions":[0]`) ||
		!strings.Contains(created.Body.String(), `"updateMode":"live"`) {
		t.Fatalf("chart display was not preserved: %s", created.Body)
	}
	project, count := "release-project", "9007199254740993"
	data.pivot = &metricsquery.MetricChartPivotResult{
		Rows: [][]*string{{nil}}, Columns: [][]*string{{&project}},
		Cells: []querymetrics.MetricChartPivotCell{{Row: 0, Column: 0, RowCount: 1, Values: map[string]*string{"count": &count}}},
	}
	result := sendPanoramaMetricRequest(t, server, http.MethodPost, chart+":query", "", testToken, http.StatusOK)
	if body := result.Body.String(); !strings.Contains(body, `"pivot":{"rows":[[null]],"columns":[["release-project"]],"cells":[{"row":0,"column":0,"rowCount":1,"values":{"count":"9007199254740993"}}]}`) ||
		!strings.Contains(body, `"buckets":[`) {
		t.Fatalf("saved pivot response lost tuple/cell data or original buckets: %s", result.Body)
	}
	updated := sendPanoramaMetricRequest(t, server, http.MethodPut, chart, settings+display+`,"revision":1,"updateMode":"snapshot"}`, testToken, http.StatusOK)
	if data.chart.Revision != 2 || data.chart.UpdateMode != "snapshot" || !strings.Contains(updated.Body.String(), `"type":"pivot"`) ||
		!strings.Contains(updated.Body.String(), `"updateMode":"snapshot"`) {
		t.Fatalf("updated chart title or display was not returned: %s", updated.Body)
	}
	data.chart.Available, data.chart.Display, data.chart.Query = false, nil, nil
	unavailable := sendPanoramaMetricRequest(t, server, http.MethodGet, chart, "", testToken, http.StatusOK)
	if body := unavailable.Body.String(); !strings.Contains(body, `"available":false`) || !strings.Contains(body, `"updateMode":"snapshot"`) ||
		strings.Contains(body, `"display"`) || strings.Contains(body, `"query"`) {
		t.Fatalf("unavailable chart exposed its settings: %s", unavailable.Body)
	}
}

func TestMetricChartOpenAPIPaths(t *testing.T) {
	var document struct {
		Paths      map[string]map[string]yaml.Node
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]yaml.Node
				AllOf      []struct {
					Ref string `yaml:"$ref"`
				} `yaml:"allOf"`
			}
		}
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &document); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"/open/v1/panorama-views/{viewId}/charts", "/open/v1/projects/{projectId}/views/{viewId}/charts"} {
		for suffix, methods := range map[string][]string{
			"": {"get", "post"}, "/{chartId}": {"get", "put", "delete"}, "/recycle-bin": {"get"},
			"/{chartId}:query": {"post"}, "/{chartId}:drilldown": {"post"}, "/{chartId}:restore": {"post"},
		} {
			for _, method := range methods {
				node, ok := document.Paths[base+suffix][method]
				if !ok {
					t.Errorf("chart operation is absent from OpenAPI: %s %s", method, base+suffix)
					continue
				}
				var operation struct{ Security []map[string][]string }
				if err := node.Decode(&operation); err != nil {
					t.Fatal(err)
				}
				application := false
				for _, scheme := range operation.Security {
					if scopes, present := scheme["applicationOAuth"]; present {
						application = true
						if !slices.Equal(scopes, []string{"work_items:read"}) {
							t.Errorf("wrong application scopes in %s %s: %v", method, base+suffix, scopes)
						}
					}
				}
				wantApplication := method == "get" && suffix != "/recycle-bin" ||
					suffix == "/{chartId}:query" || suffix == "/{chartId}:drilldown"
				if application != wantApplication {
					t.Errorf("wrong application access in OpenAPI: %s %s", method, base+suffix)
				}
			}
		}
	}
	for path := range document.Paths {
		if strings.HasPrefix(path, "/open/v1/panorama-views/{viewId}/metric-charts") {
			t.Errorf("retired metric chart path remains in OpenAPI: %s", path)
		}
	}
	schemas := document.Components.Schemas
	if !slices.Contains(schemas["MetricChartInput"].Required, "display") || !slices.Contains(schemas["MetricChart"].Required, "owner") ||
		!slices.Contains(schemas["MetricChartRecycleBinEntry"].Required, "owner") {
		t.Fatal("chart schemas do not require display on writes and owner on metadata")
	}
	if _, present := schemas["PanoramaMetricResult"].Properties["pivot"]; !present {
		t.Fatal("saved chart result does not document pivot data")
	}
	for _, name := range []string{"PanoramaMetricResult", "PanoramaMetricDrilldownPage"} {
		if _, present := schemas[name].Properties["permissionFiltered"]; !present {
			t.Errorf("%s does not document the permission filtering flag", name)
		}
	}
	for schema, fields := range map[string]string{"SavedViewInput": "SavedViewWritableFields", "ProjectViewSettings": "SavedViewMetadata"} {
		found := false
		for _, part := range schemas[schema].AllOf {
			found = found || part.Ref == "#/components/schemas/"+fields
		}
		if !found {
			t.Errorf("%s does not include the shared view fields in %s", schema, fields)
		}
	}
	for _, name := range []string{"SavedViewWritableFields", "SavedViewMetadata", "ProjectTemplateSharedView"} {
		mode := schemas[name].Properties["mode"]
		var values struct{ Enum []string }
		if err := mode.Decode(&values); err != nil || !slices.Contains(values.Enum, "metrics") {
			t.Errorf("%s does not support metrics mode: %v / %v", name, values.Enum, err)
		}
	}
}

func TestMetricChartRouteIdentifiers(t *testing.T) {
	data := &panoramaMetricChartRecycleBinHTTPStore{}
	server := testServer(t, data)
	const chartBase = testPanoramaMetricView + "/charts/"
	for _, id := range []string{"rollup", strings.ToUpper(testMetricChartID), strings.Replace(testMetricChartID, "-7000-", "-4000-", 1)} {
		for _, route := range []struct{ method, suffix string }{
			{http.MethodGet, ""}, {http.MethodPut, ""}, {http.MethodDelete, "?revision=1"},
			{http.MethodPost, ":restore"}, {http.MethodPost, ":query"}, {http.MethodPost, ":drilldown"},
		} {
			response := sendPanoramaMetricRequest(t, server, route.method, chartBase+id+route.suffix, "", testToken, http.StatusBadRequest)
			if !strings.Contains(response.Body.String(), `"code":"invalid_path"`) || data.chartID != "" || data.calls != 0 {
				t.Fatalf("invalid chart ID reached storage or used the wrong code: %s %s", id, response.Body)
			}
		}
	}
	const retiredBase = testPanoramaMetricView + "/metric-charts"
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, ""}, {http.MethodPost, ""}, {http.MethodGet, "/recycle-bin"},
		{http.MethodGet, "/" + testMetricChartID}, {http.MethodPost, "/" + testMetricChartID + ":query"},
	} {
		request := httptest.NewRequest(route.method, retiredBase+route.suffix, nil)
		request.Header.Set("Authorization", "Bearer "+testToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("retired chart path is still served: %s %s returned %d", route.method, request.URL.Path, response.Code)
		}
	}
}
