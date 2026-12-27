package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
)

type panoramaMetricDrilldownHTTPStore struct {
	panoramaMetricsHTTPStore
	input *metricsquery.PanoramaMetricDrilldownInput
}

func (s *panoramaMetricDrilldownHTTPStore) QueryPanoramaMetrics(ctx context.Context, caller metricsquery.Caller, viewID string, input metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricResult, error) {
	result, err := s.panoramaMetricsHTTPStore.QueryPanoramaMetrics(ctx, caller, viewID, input)
	for i, dimension := range input.Dimensions {
		if dimension.Kind == "project" {
			project := "project-a"
			result.Buckets[0].Keys[i] = &project
		}
	}
	return result, err
}

func (s *panoramaMetricDrilldownHTTPStore) DrilldownPanoramaMetrics(_ context.Context, caller metricsquery.Caller, viewID string, input metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	s.actor, s.viewID, s.chartID, s.input = metricsCallerPrincipal(caller), viewID, "", &input
	return sampleMetricDrilldown(input, input.Query)
}

func (s *panoramaMetricDrilldownHTTPStore) DrilldownPanoramaMetricChart(_ context.Context, caller metricsquery.Caller, viewID, chartID string, input metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	actor := metricsCallerPrincipal(caller)
	s.actor, s.viewID, s.chartID, s.input = actor, viewID, chartID, &input
	var query *metricsquery.PanoramaMetricQueryInput
	if s.chart.Query != nil {
		q := metricsquery.PanoramaMetricQueryInput{
			Object:                s.chart.Query.Object,
			IncludeDirectSubtasks: s.chart.Query.IncludeDirectSubtasks,
		}
		if s.chart.Query.DateRange != nil {
			dr := querymetrics.PanoramaMetricDateRange{StartDate: s.chart.Query.DateRange.StartDate, EndDate: s.chart.Query.DateRange.EndDate}
			q.DateRange = &dr
		}
		query = &q
	}
	page, err := sampleMetricDrilldown(input, query)
	if err == nil && actor.IsApplication() {
		for i := range page.Items {
			page.Items[i].ProjectID, page.Items[i].Project = page.Items[i].Project.ID, nil
		}
		page.PermissionFiltered = true
	}
	return page, err
}

func sampleMetricDrilldown(input metricsquery.PanoramaMetricDrilldownInput, query *metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	if input.Cursor == "stale" {
		return metricsquery.PanoramaMetricDrilldownPage{}, errs.Conflict("stale_query_cursor", "")
	}
	if input.ChartRevision > 0 && input.ChartRevision != 5 {
		return metricsquery.PanoramaMetricDrilldownPage{}, errs.Conflict("stale_metric_chart_revision", "")
	}
	item := metricsquery.PanoramaMetricDrilldownItem{
		PanoramaViewItem: metricsquery.PanoramaViewItem{Project: &panoramaquery.Project{ID: "project-a"}, TypeName: "Issue"},
		Contribution:     "9007199254740993.01",
	}
	if input.MeasureID == "ratio" {
		item.Contribution = ""
		item.Contributions = map[string]string{"base-count": "1", "base-effort": "9007199254740993.01"}
	}
	if query != nil {
		switch query.Object {
		case "node":
			minutes := 0
			allocated := "0"
			item.Record.ID = "parent-record"
			item.Contribution = "0"
			item.Object = &metricsquery.PanoramaMetricObjectItem{
				Kind: "node", ID: "review-node", ParentRecordID: "parent-record", Name: "Review", Status: "active", EstimatedMinutes: &minutes, AllocatedMinutes: &allocated,
			}
			if query.DateRange != nil {
				minutes, allocated = 31, "15.5"
				item.Contribution = allocated
				item.Object.PlannedStartDate, item.Object.PlannedDueDate = "2024-02-29", "2024-03-01"
			}
		case "subtask":
			item.Record.ID = "child-record"
			item.Contribution = "1"
			item.Object = &metricsquery.PanoramaMetricObjectItem{
				Kind: "subtask", ID: "child-record", ParentRecordID: "parent-record", Name: "Delivery task", Status: "in_review",
			}
		case "node_contributor", "subtask_contributor":
			actual, entries := int64(75), int64(2)
			item.Record.ID = "parent-record"
			item.Contribution = "1"
			item.Object = &metricsquery.PanoramaMetricObjectItem{
				Kind: query.Object, ID: "review-node", ParentRecordID: "parent-record", Name: "Review", Status: "active",
				MemberID: "former-assignee", ActualMinutes: &actual, EntryCount: &entries,
			}
			if query.Object == "subtask_contributor" {
				item.Record.ID, item.Object.ID = "child-record", "child-record"
			}
			if input.MeasureID == "entry-count" {
				item.Contribution = strconv.FormatInt(entries, 10)
			}
		case "node_personal_plan", "node_personal_workload", "node_team_workload":
			estimated, allocated, due, memberID := 120, "30", "2026-01-08", "member"
			switch query.Object {
			case "node_personal_workload":
				estimated, allocated, due = 150, "80", "2026-01-09"
			case "node_team_workload":
				estimated, allocated, due, memberID = 180, "90", "2026-01-09", "teammate"
			}
			item.Record.ID, item.Contribution = "parent-record", allocated
			item.Object = &metricsquery.PanoramaMetricObjectItem{
				Kind: query.Object, ID: "review-node", ParentRecordID: "parent-record", Name: "Review", Status: "active",
				MemberID: memberID, EstimatedMinutes: &estimated, AllocatedMinutes: &allocated,
				PlannedStartDate: "2026-01-05", PlannedDueDate: due,
			}
		case "work_item_personal_workload", "work_item_team_workload":
			estimated, allocated, memberID := 90, "45", "member"
			if query.Object == "work_item_team_workload" {
				estimated, allocated, memberID = 70, "35", "teammate"
			}
			item.Record.ID, item.Contribution = "parent-record", allocated
			item.Object = &metricsquery.PanoramaMetricObjectItem{
				Kind: query.Object, ID: item.Record.ID, ParentRecordID: item.Record.ID, Name: "Version", Status: "active",
				MemberID: memberID, EstimatedMinutes: &estimated, AllocatedMinutes: &allocated,
				PlannedStartDate: "2026-01-05", PlannedDueDate: "2026-01-06",
			}
			if query.IncludeDirectSubtasks {
				item.Record.ID, item.Object.ID = "child-record", "child-record"
				item.Object.Name = "Delivery task"
			}
			if input.MeasureID == "count" {
				item.Contribution = "1"
			}
		}
	}
	if item.Object != nil && input.MeasureID == "actual" {
		var actual int64
		if item.Object.Kind == "node" {
			actual = 75
		}
		item.Object.ActualMinutes = &actual
		item.Contribution = strconv.FormatInt(actual, 10)
	}
	return metricsquery.PanoramaMetricDrilldownPage{
		ViewRevision: input.ViewRevision, ChartRevision: input.ChartRevision, NextCursor: "continue",
		Items: []metricsquery.PanoramaMetricDrilldownItem{item},
	}, nil
}

func TestPanoramaMetricDimensionsTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const path = testPanoramaMetricView + "/metrics:query"
	const groupProject = `{"kind":"project"}`
	const groupColumn = `{"kind":"column","columnId":"stage"}`
	const measurePrefix = `{"measures":[` + testPanoramaCountMeasure + `]`
	for _, invalid := range []string{
		measurePrefix + `,"dimensions":[]}`,
		measurePrefix + `,"dimensions":null}`,
		measurePrefix + `,"dimensions":[null]}`,
		measurePrefix + `,"dimensions":[{"kind":"project","columnId":""}]}`,
		measurePrefix + `,"dimensions":[` + groupProject + `,` + groupProject + `]}`,
		measurePrefix + `,"dimensions":[` + groupColumn + `,` + groupColumn + `]}`,
		measurePrefix + `,"dimensions":[` + strings.Repeat(groupProject+`,`, 4) + groupColumn + `]}`,
		measurePrefix + `,"dimensions":` + groupProject + `}`,
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, path, invalid, testToken, http.StatusBadRequest)
	}
	if data.adHoc != nil {
		t.Fatal("malformed dimension input reached the store")
	}
	result := sendPanoramaMetricRequest(t, server, http.MethodPost, path, measurePrefix+`,"dimensions":[`+groupColumn+`,`+groupProject+`]}`, testToken, http.StatusOK)
	if data.adHoc == nil || len(data.adHoc.Dimensions) != 2 || data.adHoc.Dimensions[0].ColumnID != "stage" || data.adHoc.Dimensions[1].Kind != "project" ||
		strings.Contains(result.Body.String(), `"key":`) || !strings.Contains(result.Body.String(), `"keys":[null,"project-a"]`) {
		t.Fatalf("dimension order or keyed aggregate shape changed: %+v %s", data.adHoc, result.Body)
	}
	single := sendPanoramaMetricRequest(t, server, http.MethodPost, path, measurePrefix+`,"dimensions":[`+groupProject+`]}`, testToken, http.StatusOK)
	if data.adHoc == nil || len(data.adHoc.Dimensions) != 1 || data.adHoc.Dimensions[0].Kind != "project" || !strings.Contains(single.Body.String(), `"keys":["project-a"]`) {
		t.Fatalf("single dimension or bucket keys changed: %+v %s", data.adHoc, single.Body)
	}
	total := sendPanoramaMetricRequest(t, server, http.MethodPost, path, measurePrefix+`}`, testToken, http.StatusOK)
	if data.adHoc == nil || len(data.adHoc.Dimensions) != 0 || !strings.Contains(total.Body.String(), `"keys":[]`) {
		t.Fatalf("grand total must have zero keys: %+v %s", data.adHoc, total.Body)
	}
}

func TestPanoramaMetricDrilldownTransport(t *testing.T) {
	data := &panoramaMetricDrilldownHTTPStore{}
	server := testServer(t, data)
	const adHoc = testPanoramaMetricView + "/metrics:drilldown"
	const saved = testPanoramaMetricView + "/charts/" + testMetricChartID + ":drilldown"
	const query = `{"dimensions":[{"kind":"column","columnId":"stage"},{"kind":"project"}],"measures":[{"id":"effort","operation":"sum","columnId":"effort"}]}`
	const common = `{"keys":[null,"project-a"],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	const adHocInput = common + `,"query":` + query + `}`
	const savedInput = common + `,"chartRevision":5,"limit":50,"cursor":"anchor"}`
	for _, item := range []struct{ path, input string }{
		{adHoc, common + `}`},
		{adHoc, common + `,"query":` + query + `,"chartRevision":5}`},
		{adHoc, `{"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":null,"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[null,1],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[null,""],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[null,"` + string([]byte{0xff}) + `"],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[null,null,null,null,null],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[null,"` + strings.Repeat("件", 1366) + `"],"measureId":"effort","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[],"measureId":"bad id","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + query + `}`},
		{adHoc, `{"keys":[],"measureId":"effort","viewRevision":0,"query":` + query + `}`},
		{adHoc, common + `,"query":` + query + `,"limit":0}`},
		{adHoc, common + `,"query":` + query + `,"limit":101}`},
		{adHoc, common + `,"query":` + query + `,"limit":true}`},
		{adHoc, common + `,"query":` + query + `,"limit":null}`},
		{adHoc, common + `,"query":` + query + `,"cursor":null}`},
		{adHoc, common + `,"query":` + query + `,"cursor":"` + strings.Repeat("x", 4097) + `"}`},
		{saved, common + `}`},
		{saved, common + `,"ChartRevision":5}`},
		{saved, common + `,"chartRevision":5,"query":` + query + `}`},
		{saved, common + `,"chartRevision":5,"keys":[null]}`},
		{saved, common + `,"chartRevision":5,"sourceRevision":"` + testMetricBoardSourceRevision + `"}`},
		{saved + "?limit=1", savedInput},
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, item.path, item.input, testToken, http.StatusBadRequest)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, adHoc, adHocInput, "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodPost, adHoc, adHocInput, oauthTestAccessToken, http.StatusForbidden)
	if data.input != nil {
		t.Fatal("malformed or unauthorized drilldown reached the store")
	}
	const grandTotal = `{"keys":[],"measureId":"count","viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","query":` + testPanoramaCountQuery + `}`
	sendPanoramaMetricRequest(t, server, http.MethodPost, adHoc, grandTotal, testToken, http.StatusOK)
	if data.input.Keys == nil || len(data.input.Keys) != 0 || data.input.Query == nil {
		t.Fatalf("grand total lost its explicit empty keys: %+v", data.input)
	}
	result := sendPanoramaMetricRequest(t, server, http.MethodPost, adHoc, adHocInput, testToken, http.StatusOK)
	if data.input.Query == nil || len(data.input.Query.Dimensions) != 2 || len(data.input.Keys) != 2 || data.input.Keys[0] != nil || *data.input.Keys[1] != "project-a" ||
		data.input.ChartRevision != 0 || data.input.ViewRevision != testPanoramaMetricReadRevision || data.input.MeasureID != "effort" || data.viewID != "portfolio" || data.actor.MemberID != "member" {
		t.Fatalf("ad hoc drilldown input changed: %+v", data.input)
	}
	if !strings.Contains(result.Body.String(), `"contribution":"9007199254740993.01"`) || !strings.Contains(result.Body.String(), `"nextCursor":"continue"`) ||
		!strings.Contains(result.Body.String(), `"viewRevision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`) || strings.Contains(result.Body.String(), `"chartRevision"`) ||
		strings.Contains(result.Body.String(), `"contributions"`) {
		t.Fatalf("ad hoc drilldown response changed: %s", result.Body)
	}
	result = sendPanoramaMetricRequest(t, server, http.MethodPost, saved, savedInput, testToken, http.StatusOK)
	if data.input.Query != nil || data.input.ChartRevision != 5 || data.input.Cursor != "anchor" || data.input.Limit != 50 || data.chartID != testMetricChartID ||
		!strings.Contains(result.Body.String(), `"chartRevision":5`) || strings.Contains(result.Body.String(), `"query"`) {
		t.Fatalf("saved drilldown crossed its revision or query boundary: %+v %s", data.input, result.Body)
	}
	appResult := sendPanoramaMetricRequest(t, server, http.MethodPost, saved, savedInput, oauthTestAccessToken, http.StatusOK)
	if !data.actor.IsApplication() || data.chartID != testMetricChartID ||
		!strings.Contains(appResult.Body.String(), `"projectId":"project-a"`) || strings.Contains(appResult.Body.String(), `"project":`) {
		t.Fatalf("saved application drilldown lost its caller or project projection: %s", appResult.Body)
	}
	staleCursor := sendPanoramaMetricRequest(t, server, http.MethodPost, saved, strings.Replace(savedInput, `"anchor"`, `"stale"`, 1), testToken, http.StatusConflict)
	if !strings.Contains(staleCursor.Body.String(), `"stale_query_cursor"`) {
		t.Fatalf("stale drilldown cursor did not preserve its error code: %s", staleCursor.Body)
	}
	staleChart := sendPanoramaMetricRequest(t, server, http.MethodPost, saved, strings.Replace(savedInput, `"chartRevision":5`, `"chartRevision":4`, 1), testToken, http.StatusConflict)
	if !strings.Contains(staleChart.Body.String(), `"stale_metric_chart_revision"`) {
		t.Fatalf("stale drilldown revision did not preserve its error code: %s", staleChart.Body)
	}
}
