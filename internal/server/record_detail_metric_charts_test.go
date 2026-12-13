package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const testDetailChartRecordID = "019951e3-2c18-7000-8000-000000000041"

const testRecordDetailChartsPath = "/open/v1/projects/delivery/records/" + testDetailChartRecordID + "/charts"

const testDetailChartDraftFields = `"key":"delivery-total","name":"Delivery total","query":` + testPanoramaCountQuery + `,"display":{"type":"table"}`

const testDetailChartRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const staleDetailChartRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type recordDetailChartsHTTPStore struct {
	panoramaMetricsHTTPStore
	projectID string
	recordID  string
	drilldown metricsquery.RecordDetailMetricChartDrilldownInput
	calls     int
}

func (s *recordDetailChartsHTTPStore) captureDetailChart(actor testworld.Actor, projectID, recordID, chartID string) {
	s.actor, s.projectID, s.recordID, s.chartID = actor, projectID, recordID, chartID
	s.calls++
}

func (s *recordDetailChartsHTTPStore) RecordDetailMetricCharts(_ context.Context, caller metricsquery.Caller, projectID, recordID string) ([]metricsquery.MetricChart, error) {
	actor := metricsCallerPrincipal(caller)
	s.captureDetailChart(actor, projectID, recordID, "")
	if !actor.IsApplication() {
		return nil, nil
	}
	return []metricsquery.MetricChart{{ID: testMetricChartID, Name: "Delivery total", Revision: 2, Available: true,
		Owner:   metricsquery.MetricChartOwner{Kind: "work_item_type_detail", ID: "delivery", ProjectID: projectID},
		Display: &metricsquery.MetricChartDisplay{Type: "table"}}}, nil
}

func (s *recordDetailChartsHTTPStore) QueryRecordDetailMetricChart(_ context.Context, caller metricsquery.Caller, projectID, recordID, chartID string) (metricsquery.RecordDetailMetricChartResult, error) {
	s.captureDetailChart(metricsCallerPrincipal(caller), projectID, recordID, chartID)
	return metricsquery.RecordDetailMetricChartResult{DefinitionRevision: 7, RecordRevision: testDetailChartRevision, ChartRevision: 2, PermissionFiltered: true,
		Buckets: samplePanoramaMetricResult().Buckets}, nil
}

func (s *recordDetailChartsHTTPStore) DrilldownRecordDetailMetricChart(_ context.Context, caller metricsquery.Caller, projectID, recordID, chartID string,
	input metricsquery.RecordDetailMetricChartDrilldownInput,
) (metricsquery.RecordDetailMetricChartDrilldownPage, error) {
	s.captureDetailChart(metricsCallerPrincipal(caller), projectID, recordID, chartID)
	s.drilldown = input
	if input.RecordRevision != testDetailChartRevision {
		return metricsquery.RecordDetailMetricChartDrilldownPage{}, errs.Conflict("stale_revision", "")
	}
	return metricsquery.RecordDetailMetricChartDrilldownPage{DefinitionRevision: input.DefinitionRevision, RecordRevision: input.RecordRevision,
		ChartRevision: input.ChartRevision, PermissionFiltered: true, Items: []metricsquery.PanoramaMetricDrilldownItem{}}, nil
}

func TestRecordDetailMetricChartTransport(t *testing.T) {
	data := &recordDetailChartsHTTPStore{}
	server := testServer(t, data)
	const query = testRecordDetailChartsPath + "/" + testMetricChartID + ":query"
	const drilldown = testRecordDetailChartsPath + "/" + testMetricChartID + ":drilldown"
	const input = `{"keys":[],"measureId":"count","definitionRevision":7,"chartRevision":2`
	const recordRevision = `"recordRevision":"` + testDetailChartRevision + `"`
	send := func(method, path, body, token string, status int) string {
		t.Helper()
		return sendPanoramaMetricRequest(t, server, method, path, body, token, status).Body.String()
	}
	for _, test := range []struct{ path, body string }{
		{testRecordDetailChartsPath + "/delivery-total:query", ""},
		{query, `{"filter":{"fieldId":"priority","operator":"is_set"}}`},
		{query + "?search=override", ""},
		{drilldown, input + `}`},
		{drilldown, input + `,"recordRevision":4}`},
		{drilldown, input + `,"recordRevision":"4"}`},
		{drilldown, input + `,` + recordRevision + `,"RecordRevision":"` + staleDetailChartRevision + `"}`},
		{drilldown, input + `,` + recordRevision + `,"viewRevision":7}`},
		{drilldown, input + `,` + recordRevision + `,"query":` + testPanoramaCountQuery + `}`},
		{drilldown, `{"keys":[],"measureId":"count",` + recordRevision + `,"chartRevision":2}`},
	} {
		send(http.MethodPost, test.path, test.body, testToken, http.StatusBadRequest)
	}
	if data.calls != 0 {
		t.Fatal("an invalid detail chart request reached storage")
	}
	if body := send(http.MethodGet, testRecordDetailChartsPath, "", testToken, http.StatusOK); strings.TrimSpace(body) != `{"items":[]}` {
		t.Fatalf("empty detail charts did not serialize as an array: %s", body)
	}
	metadata := send(http.MethodGet, testRecordDetailChartsPath, "", oauthTestAccessToken, http.StatusOK)
	if !strings.Contains(metadata, `"owner":{"kind":"work_item_type_detail","id":"delivery","projectId":"delivery"}`) ||
		!strings.Contains(metadata, `"display":{"type":"table"}`) || strings.Contains(metadata, `"query"`) {
		t.Fatalf("published detail metadata lost its owner/display or revealed query settings: %s", metadata)
	}
	for _, path := range []string{query, drilldown} {
		body := ""
		if path == drilldown {
			body = input + `,` + recordRevision + `,"limit":2,"cursor":"anchor"}`
		}
		result := send(http.MethodPost, path, body, oauthTestAccessToken, http.StatusOK)
		for _, fragment := range []string{`"definitionRevision":7`, recordRevision, `"chartRevision":2`, `"permissionFiltered":true`} {
			if !strings.Contains(result, fragment) {
				t.Fatalf("detail chart result lost %s: %s", fragment, result)
			}
		}
		if strings.Contains(result, `"viewRevision"`) || !data.actor.IsApplication() || data.projectID != "delivery" ||
			data.recordID != testDetailChartRecordID || data.chartID != testMetricChartID {
			t.Fatalf("detail chart result used the wrong anchor, chart, or caller: %s", result)
		}
	}
	if data.drilldown.Keys == nil || data.drilldown.RecordRevision != testDetailChartRevision || data.drilldown.DefinitionRevision != 7 ||
		data.drilldown.ChartRevision != 2 || data.drilldown.Limit != 2 || data.drilldown.Cursor != "anchor" {
		t.Fatalf("detail chart drilldown lost its exact request: %+v", data.drilldown)
	}
	stale := send(http.MethodPost, drilldown, input+`,"recordRevision":"`+staleDetailChartRevision+`"}`, testToken, http.StatusConflict)
	if !strings.Contains(stale, `"stale_revision"`) {
		t.Fatalf("stale detail anchor did not return its domain conflict: %s", stale)
	}
}

func TestDetailMetricChartDefinitionTransport(t *testing.T) {
	const projectDraft = "/open/v1/projects/allowed/definition-draft"
	const templateDraft = "/open/v1/templates/configured/draft"
	definition := func(charts string) string {
		return `{"types":[{"id":"delivery","key":"delivery","name":"Delivery","fieldBindings":[],"roleIds":[],"workflowIds":["review"],"detailMetricCharts":` +
			charts + `}],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[]}`
	}
	projectStore := &projectDefinitionDraftHTTPStore{}
	templateStore := &projectTemplateTestStore{}
	serveProject := testServer(t, projectStore)
	serveTemplate := testServer(t, templateStore)
	save := func(charts string, status int) {
		t.Helper()
		sendPanoramaMetricRequest(t, serveProject, http.MethodPut, projectDraft,
			`{"revision":0,"baseProjectRevision":4,"configuration":`+definition(charts)+`}`, testToken, status)
		sendPanoramaMetricRequest(t, serveTemplate, http.MethodPut, templateDraft,
			`{"name":"Configured","draftRevision":1,"definition":`+definition(charts)+`}`, testToken, status)
	}
	chartWithSource := func(source string) string {
		return "{" + testDetailChartDraftFields + `,"source":` + source + "}"
	}
	const hierarchy = `{"kind":"hierarchy_children","typeId":"step"}`
	one := chartWithSource(hierarchy)
	for _, malformed := range []string{
		`null`, `[null]`, `[{` + testDetailChartDraftFields + `}]`,
		`[` + one + `,` + one + `]`,
		`[` + chartWithSource(`{"kind":"relation","relationId":"depends"}`) + `]`,
		`[` + chartWithSource(`{"kind":"relation","relationId":"depends","direction":"forward","typeId":"step"}`) + `]`,
		`[` + chartWithSource(`{"kind":"node_subtasks","nodeId":"approve"}`) + `]`,
		`[` + chartWithSource(`{"kind":"node_subtasks","workflowId":"review","nodeId":"approve","NodeId":"other"}`) + `]`,
		`[` + strings.Replace(one, `"key":"delivery-total"`, `"id":"delivery-total"`, 1) + `]`,
		`[` + strings.Replace(one, `"measures"`, `"object":"node","measures"`, 1) + `]`,
		`[` + strings.Replace(one, `"measures"`, `"includeDirectSubtasks":true,"measures"`, 1) + `]`,
		`[` + strings.Replace(one, `{"type":"table"}`, `{"type":"pie"}`, 1) + `]`,
		`[` + strings.Replace(one, `"display":`, `"updateMode":null,"display":`, 1) + `]`,
		`[` + strings.Replace(one, `"display":`, `"updateMode":"manual","display":`, 1) + `]`,
	} {
		save(malformed, http.StatusBadRequest)
	}
	if projectStore.saves != 0 || templateStore.draft.Definition != nil {
		t.Fatal("invalid detail chart definitions reached storage")
	}
	two := strings.Replace(chartWithSource(`{"kind":"relation","relationId":"depends","direction":"reverse"}`), "delivery-total", "linked", 1)
	three := strings.Replace(chartWithSource(`{"kind":"node_subtasks","workflowId":"review","nodeId":"approve","typeId":"step"}`), "delivery-total", "review-tasks", 1)
	three = strings.Replace(three, `"display":`, `"updateMode":"snapshot","display":`, 1)
	save(`[`+one+`,`+two+`,`+three+`]`, http.StatusOK)
	for _, config := range []configmodel.ProjectDefinition{projectStore.save.Configuration, *templateStore.draft.Definition} {
		charts := config.Types[0].DetailMetricCharts
		if len(charts) != 3 || charts[0].Key != "delivery-total" || charts[0].Source.TypeID != "step" ||
			charts[1].Source.RelationID != "depends" || charts[1].Source.Direction != "reverse" ||
			charts[2].Source.WorkflowID != "review" || charts[2].Source.NodeID != "approve" ||
			len(charts[2].Query.Measures) != 1 || charts[2].Display.Type != "table" || charts[2].UpdateMode != "snapshot" {
			t.Fatalf("portable detail chart definitions lost their source/query/display: %+v", charts)
		}
	}
}

func TestRecordDetailMetricChartOpenAPI(t *testing.T) {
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
	const base = "/open/v1/projects/{projectId}/records/{recordId}/charts"
	for _, route := range []struct{ path, method string }{
		{base, "get"}, {base + "/{chartId}:query", "post"}, {base + "/{chartId}:drilldown", "post"},
	} {
		path := document.Paths[route.path]
		node, ok := path[route.method]
		if !ok || len(path) != 2 {
			t.Fatalf("expected exactly one detail chart read operation at %s: %+v", route.path, path)
		}
		var op struct{ Security []map[string][]string }
		if err := node.Decode(&op); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(op.Security, func(scheme map[string][]string) bool {
			return slices.Equal(scheme["applicationOAuth"], []string{"work_items:read"})
		}) {
			t.Errorf("missing exact application read scope at %s", route.path)
		}
	}
	if _, ok := document.Components.Schemas["ProjectWorkItemType"].Properties["detailMetricCharts"]; !ok {
		t.Fatal("detail charts are missing from the shared definition schema")
	}
	for _, name := range []string{"RecordDetailMetricChartResult", "RecordDetailMetricChartDrilldownInput", "RecordDetailMetricChartDrilldownPage"} {
		schema := document.Components.Schemas[name]
		for _, revision := range []string{"definitionRevision", "recordRevision", "chartRevision"} {
			if !slices.Contains(schema.Required, revision) {
				t.Errorf("%s is missing required %s", name, revision)
			}
		}
		property := schema.Properties["recordRevision"]
		var revision struct {
			Ref string `yaml:"$ref"`
		}
		if err := property.Decode(&revision); err != nil || revision.Ref != "#/components/schemas/WorkItemRevision" {
			t.Errorf("%s must use the scoped work item revision: %q, %v", name, revision.Ref, err)
		}
		if _, ok := schema.Properties["viewRevision"]; ok {
			t.Errorf("%s includes a view revision", name)
		}
	}
}
