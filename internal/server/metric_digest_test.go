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
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const testMetricDigestProjectChart = `{"kind":"project_view","chartId":"` + testMetricChartID + `","projectId":"delivery","viewId":"release"}`

const testMetricDigestPanoramaChart = `{"kind":"panorama_view","chartId":"` + testMissingMetricChartID + `","viewId":"portfolio"}`

const testMetricDigestBoardChart = `{"kind":"metric_board","chartId":"019951e3-2c18-7000-8000-000000000013","boardId":"` + testMetricBoardID + `"}`

const testMetricDigestDetailChart = `{"kind":"work_item_type_detail","chartId":"` + testMetricChartID + `","projectId":"delivery","recordId":"` + testDetailChartRecordID + `"}`

func TestMetricDigestScheduleTransport(t *testing.T) {
	const rulePath = automationChannelRulePath
	const trigger = `{"eventType":"automation.recurring_scheduled","schedule":{"frequency":"week","every":2,"startDate":"2026-12-01","localTime":"09:00","timeZone":"Asia/Singapore","weekday":2}}`
	const charts = `[` + testMetricDigestProjectChart + `,` + testMetricDigestPanoramaChart + `,` + testMetricDigestBoardChart + `]`
	const action = `{"kind":"send_metric_digest","charts":` + charts + `,"memberIds":["m-1","m-2"]}`
	const channelAction = `{"kind":"send_metric_digest","charts":` + charts + `,"channelId":"` + testNotificationChannelID + `"}`
	rule := func(trigger, action, extra string) string {
		return `{"name":"Weekly report","installationId":"executor","enabled":true,"trigger":` + trigger + `,"actions":[` + action + `]` + extra + `}`
	}

	data := &channelAutomationHTTPStore{}
	server := testServer(t, data)
	for _, body := range []string{
		rule(`{"eventType":"work_item.updated","typeId":"task"}`, action, ""),
		rule(trigger, `{"kind":"set_fields","values":{"message":"done"}}`, ""),
		rule(trigger, action, `,"conditions":[{"fieldId":"priority","operator":"eq","value":"high"}]`),
		rule(trigger, action, `,"conditions":null`),
		rule(trigger, action+","+action, ""),
		rule(strings.Replace(trigger, `"schedule"`, `"typeId":"task","schedule"`, 1), action, ""),
		rule(strings.Replace(trigger, `"schedule"`, `"collection"`, 1), action, ""),
		rule(strings.Replace(trigger, `"frequency"`, `"filters":[],"frequency"`, 1), action, ""),
		rule(strings.Replace(trigger, `"weekday":2`, `"weekday":0`, 1), action, ""),
		rule(strings.Replace(trigger, `"weekday":2`, `"Weekday":2`, 1), action, ""),
		rule(strings.Replace(trigger, `"weekday":2`, `"weekday":2,"monthDay":31`, 1), action, ""),
		rule(strings.Replace(trigger, `"09:00"`, `"9:00"`, 1), action, ""),
		rule(strings.Replace(trigger, `"every":2`, `"every":366`, 1), action, ""),
		rule(trigger, strings.Replace(action, charts, "[]", 1), ""),
		rule(trigger, strings.Replace(action, charts, `[`+strings.Repeat(testMetricDigestProjectChart+",", 10)+testMetricDigestPanoramaChart+`]`, 1), ""),
		rule(trigger, strings.Replace(action, testMetricDigestPanoramaChart, testMetricDigestProjectChart, 1), ""),
		rule(trigger, strings.Replace(action, testMissingMetricChartID, testMetricChartID, 1), ""),
		rule(trigger, strings.Replace(action, testMetricDigestPanoramaChart, testMetricDigestDetailChart, 1), ""),
		rule(trigger, strings.Replace(action, `"viewId"`, `"ViewId"`, 1), ""),
		rule(trigger, strings.Replace(action, `"viewId"`, `"recordId":"","viewId"`, 1), ""),
		rule(trigger, strings.Replace(action, `"m-2"`, `"m-1"`, 1), ""),
		rule(trigger, strings.Replace(action, `"m-2"`, `null`, 1), ""),
		rule(trigger, strings.Replace(action, `"memberIds"`, `"channelId":"`+testNotificationChannelID+`","memberIds"`, 1), ""),
		rule(trigger, strings.Replace(action, `"memberIds"`, `"recipients"`, 1), ""),
		rule(trigger, strings.Replace(action, `"charts"`, `"notificationTemplate":{"title":"private"},"charts"`, 1), ""),
		rule(trigger, strings.Replace(channelAction, testNotificationChannelID, "channel-name", 1), ""),
		strings.Replace(rule(trigger, action, ""), `"trigger"`, `"Trigger"`, 1),
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPut, rulePath, body, testToken, http.StatusBadRequest)
		if len(data.rule.Actions) != 0 || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid metric digest reached the Store or returned the wrong code: %s %s", body, response.Body)
		}
	}

	template := `{"id":"weekly","name":"Weekly report","trigger":` + trigger + `,"actions":[` + action + `]}`
	for _, route := range []struct{ path, prefix string }{
		{"/open/v1/projects/project/configuration", `{"revision":2`},
		{"/open/v1/templates/configured/draft", `{"name":"Project template","draftRevision":1`},
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPut, route.path, route.prefix+`,"automationTemplates":[`+template+`]}`,
			testToken, http.StatusBadRequest)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPut, rulePath, rule(trigger, action, `,"conditions":[]`), testToken, http.StatusOK)
	if got := data.rule; got.Trigger.TypeID != "" || got.Trigger.Schedule == nil || got.Trigger.Schedule.Weekday != 2 ||
		len(got.Actions) != 1 || len(got.Actions[0].Charts) != 3 || got.Actions[0].Charts[0].ProjectID != "delivery" || got.Actions[0].Charts[1].ViewID != "portfolio" ||
		got.Actions[0].Charts[2].BoardID != testMetricBoardID || !slices.Equal(got.Actions[0].MemberIDs, []string{"m-1", "m-2"}) {
		t.Fatalf("recurring rule lost schedule, chart order or recipient IDs: %+v", got)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPut, rulePath, rule(trigger, channelAction, ""), testToken, http.StatusOK)
	if got := data.rule.Actions; len(got) != 1 || got[0].ChannelID != testNotificationChannelID || len(got[0].MemberIDs) != 0 || got[0].Kind != automationSendMetricDigest {
		t.Fatalf("recurring rule lost notification channel: %+v", got)
	}
	scheduled := time.Date(2026, time.December, 1, 1, 0, 0, 0, time.UTC)
	data.previewResult = automationmodel.AutomationPreview{RuleID: "rule", RuleRevision: 2, ActionKind: automationSendMetricDigest,
		ScheduledFor: &scheduled, OccurrenceDate: "2026-12-01", Status: "would_apply"}
	for _, body := range []string{`{}`, `{"expectedRevision":2}`} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, rulePath+":preview", body, testToken, http.StatusOK)
		if text := response.Body.String(); !strings.Contains(text, `"scheduledFor":"2026-12-01T01:00:00Z"`) ||
			strings.Contains(text, `"rows"`) || strings.Contains(text, `"memberIds"`) {
			t.Fatalf("schedule preview lost its timing or exposed chart results: %s", text)
		}
	}
	if data.preview.ExpectedRevision == nil || *data.preview.ExpectedRevision != 2 ||
		data.preview.EventID != "" || data.preview.RecordID != "" || data.preview.NodeID != "" {
		t.Fatalf("invalid record-less preview input: %+v", data.preview)
	}
	for _, body := range []string{`{"eventId":""}`, `{"recordId":""}`, `{"nodeId":"review"}`, `{"ExpectedRevision":2}`} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, rulePath+":preview", body, testToken, http.StatusBadRequest)
	}
	data.runs.Items = []automationmodel.AutomationRun{{ID: "run", OriginKind: "metric_digest", RuleID: "rule", RuleRevision: 2,
		ScheduledFor: &scheduled, OccurrenceDate: "2026-12-01", Status: "succeeded", ProcessedAt: scheduled}}
	response := sendPanoramaMetricRequest(t, server, http.MethodGet, rulePath+"/runs", "", testToken, http.StatusOK)
	if text := response.Body.String(); !strings.Contains(text, `"originKind":"metric_digest"`) ||
		!strings.Contains(text, `"occurrenceDate":"2026-12-01"`) || strings.Contains(text, `"sourceRecordId"`) {
		t.Fatalf("record-less run receipt has the wrong wire shape: %s", text)
	}
}

type metricDigestHTTPStore struct {
	memberNotificationHTTPStore
	metricsReaderStub
	content     notificationbiz.NotificationContent
	detailID    string
	chart       notificationmodel.MetricChartRef
	exportActor testworld.Actor
	detailErr   error
	exportErr   error
}

type metricsReaderStub struct{}

func (metricsReaderStub) QueryPanoramaMetrics(context.Context, metricsquery.Caller, string, metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricResult, error) {
	return metricsquery.PanoramaMetricResult{}, nil
}

func (metricsReaderStub) DrilldownPanoramaMetrics(context.Context, metricsquery.Caller, string, metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	return metricsquery.PanoramaMetricDrilldownPage{}, nil
}

func (metricsReaderStub) QueryPanoramaMetricChart(context.Context, metricsquery.Caller, string, string) (metricsquery.PanoramaMetricResult, error) {
	return metricsquery.PanoramaMetricResult{}, nil
}

func (metricsReaderStub) DrilldownPanoramaMetricChart(context.Context, metricsquery.Caller, string, string, metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	return metricsquery.PanoramaMetricDrilldownPage{}, nil
}

func (metricsReaderStub) QueryProjectViewMetricChart(context.Context, metricsquery.Caller, string, string, string) (metricsquery.ProjectViewMetricResult, error) {
	return metricsquery.ProjectViewMetricResult{}, nil
}

func (metricsReaderStub) DrilldownProjectViewMetricChart(context.Context, metricsquery.Caller, string, string, string, metricsquery.ProjectViewMetricDrilldownInput) (metricsquery.ProjectViewMetricDrilldownPage, error) {
	return metricsquery.ProjectViewMetricDrilldownPage{}, nil
}

func (metricsReaderStub) QueryMetricBoardChart(context.Context, metricsquery.Caller, string, string) (metricsquery.MetricBoardChartResult, error) {
	return metricsquery.MetricBoardChartResult{}, nil
}

func (metricsReaderStub) DrilldownMetricBoardChart(context.Context, metricsquery.Caller, string, string, metricsquery.MetricBoardChartDrilldownInput) (metricsquery.MetricBoardChartDrilldownPage, error) {
	return metricsquery.MetricBoardChartDrilldownPage{}, nil
}

func (metricsReaderStub) RecordDetailMetricCharts(context.Context, metricsquery.Caller, string, string) ([]metricsquery.MetricChart, error) {
	return nil, nil
}

func (metricsReaderStub) QueryRecordDetailMetricChart(context.Context, metricsquery.Caller, string, string, string) (metricsquery.RecordDetailMetricChartResult, error) {
	return metricsquery.RecordDetailMetricChartResult{}, nil
}

func (metricsReaderStub) DrilldownRecordDetailMetricChart(context.Context, metricsquery.Caller, string, string, string, metricsquery.RecordDetailMetricChartDrilldownInput) (metricsquery.RecordDetailMetricChartDrilldownPage, error) {
	return metricsquery.RecordDetailMetricChartDrilldownPage{}, nil
}

func (metricsReaderStub) MetricChartSnapshotHistory(context.Context, metricsquery.Caller, metricsquery.MetricChartRef) ([]metricsquery.MetricChartSnapshot, error) {
	return nil, nil
}

func (metricsReaderStub) MetricChartSnapshot(context.Context, metricsquery.Caller, string) (metricsquery.MetricChartSnapshot, error) {
	return metricsquery.MetricChartSnapshot{}, nil
}

func (metricsReaderStub) ExportMetricChartCSV(context.Context, metricsquery.Caller, metricsquery.MetricChartRef) (metricsquery.ExportResult, error) {
	return metricsquery.ExportResult{}, nil
}

func (metricsReaderStub) QueryFlowMetrics(context.Context, metricsquery.Caller, string, metricsquery.FlowMetricsQueryInput) (metricsquery.FlowMetricsResult, error) {
	return metricsquery.FlowMetricsResult{}, nil
}

func (s *metricDigestHTTPStore) MemberMetricDigest(_ context.Context, actor authz.Subject, notificationID string) (notificationbiz.NotificationContent, error) {
	s.actor, s.detailID = actor, notificationID
	return s.content, s.detailErr
}

func (s *metricDigestHTTPStore) ExportMetricChartCSV(_ context.Context, caller metricsquery.Caller, ref metricsquery.MetricChartRef) (metricsquery.ExportResult, error) {
	s.exportActor, s.chart = metricsCallerPrincipal(caller), ref
	return metricsquery.ExportResult{CSV: []byte("row_count,metric:effort\n1,-9007199254740993.01\n"), Count: 1}, metricsTestErr(s.exportErr)
}

func TestMemberMetricDigestTransport(t *testing.T) {
	const list = "/open/v1/me/notifications"
	const id = "019951e3-2c18-7000-8000-000000000061"
	const detail = list + "/" + id + "/metric-digest"
	data := &metricDigestHTTPStore{}
	server := testServer(t, data)
	scheduled := time.Date(2026, time.December, 1, 1, 0, 0, 0, time.UTC)
	metric, count := "-9007199254740993.01", "1"
	data.content = notificationbiz.NotificationContent{Title: "Weekly report", MetricDigest: &notification.MetricDigestContent{
		ScheduledFor: scheduled,
		Charts: []notification.MetricDigestChart{
			{Available: true, Name: "Delivery", Chart: &notificationmodel.MetricChartRef{Kind: "project_view", ChartID: testMetricChartID,
				ProjectID: "delivery", ViewID: "release"}, Columns: []string{"row_count", "metric:effort"}, Rows: [][]*string{{&count, &metric}}},
			{Available: false, Name: "Unavailable"},
		},
	}}
	data.page.Items = []notificationbiz.MemberNotification{{ID: id, Kind: "metric_digest", ProjectID: "delivery",
		Content: &notificationbiz.NotificationContent{Title: "Weekly report", DigestURL: detail}, MergeCount: 1,
		CreatedAt: scheduled, LatestAt: scheduled}}
	sendPanoramaMetricRequest(t, server, http.MethodGet, detail, "", "", http.StatusUnauthorized)
	sendPanoramaMetricRequest(t, server, http.MethodGet, detail, "", oauthTestAccessToken, http.StatusForbidden)
	sendPanoramaMetricRequest(t, server, http.MethodGet, detail+"?memberId=someone-else", "", testToken, http.StatusBadRequest)
	if data.detailID != "" {
		t.Fatal("unauthorized or malformed detail request reached the Store")
	}
	inbox := sendPanoramaMetricRequest(t, server, http.MethodGet, list+"?kind=metric_digest&projectId=delivery", "", testToken, http.StatusOK)
	if body := inbox.Body.String(); data.query.Kind != "metric_digest" || data.query.ProjectID != "delivery" ||
		!strings.Contains(body, `"digestUrl":"`+detail+`"`) || strings.Contains(body, `"rows"`) {
		t.Fatalf("inbox returned the wrong digest summary: %s", body)
	}
	result := sendPanoramaMetricRequest(t, server, http.MethodGet, detail, "", testToken, http.StatusOK)
	if body := result.Body.String(); data.detailID != id || data.actor.MemberID() == "" || data.actor.Kind() != authz.Member ||
		!strings.Contains(body, `"metricDigest":{"scheduledFor":"2026-12-01T01:00:00Z"`) ||
		!strings.Contains(body, `"rows":[["1","-9007199254740993.01"]]`) ||
		!strings.Contains(body, `{"available":false,"name":"Unavailable"}`) {
		t.Fatalf("digest detail lost schedule, aggregate or placeholders: %s", body)
	}
	data.detailErr = &errs.Error{Code: "member_notification_not_found", Status: http.StatusNotFound}
	denied := sendPanoramaMetricRequest(t, server, http.MethodGet, detail, "", testToken, http.StatusNotFound)
	if !strings.Contains(denied.Body.String(), `"code":"member_notification_not_found"`) || strings.Contains(denied.Body.String(), `"metricDigest"`) {
		t.Fatalf("inaccessible digest did not return a generic missing error: %s", denied.Body)
	}
}

func TestMetricChartCSVTransport(t *testing.T) {
	const path = "/open/v1/metric-charts:export"
	data := &metricDigestHTTPStore{}
	server := testServer(t, data)
	for _, body := range []string{`{}`, `{"chart":null}`, `{"Chart":` + testMetricDigestProjectChart + `}`,
		`{"chart":` + testMetricDigestProjectChart + `,"query":{}}`,
		`{"chart":` + strings.Replace(testMetricDigestBoardChart, testMetricBoardID, "board-name", 1) + `}`} {
		sendPanoramaMetricRequest(t, server, http.MethodPost, path, body, testToken, http.StatusBadRequest)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPost, path+"?format=csv", `{"chart":`+testMetricDigestProjectChart+`}`, testToken, http.StatusBadRequest)
	if data.chart.ChartID != "" {
		t.Fatal("invalid export reached the Store")
	}
	for _, chart := range []struct{ body, kind, token string }{
		{testMetricDigestProjectChart, "project_view", oauthTestAccessToken},
		{testMetricDigestPanoramaChart, "panorama_view", oauthTestAccessToken},
		{testMetricDigestBoardChart, "metric_board", testToken},
		{testMetricDigestDetailChart, "work_item_type_detail", testToken},
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPost, path, `{"chart":`+chart.body+`}`, chart.token, http.StatusOK)
		header := response.Header()
		if data.chart.Kind != chart.kind || data.exportActor.IsApplication() != (chart.token == oauthTestAccessToken) ||
			header.Get("Content-Type") != "text/csv; charset=utf-8" || header.Get("X-Content-Type-Options") != "nosniff" ||
			header.Get("Content-Disposition") != `attachment; filename="metric-chart.csv"` || header.Get("X-Exported-Rows") != "1" ||
			response.Body.String() != "row_count,metric:effort\n1,-9007199254740993.01\n" {
			t.Fatalf("incorrect CSV attachment for %s: %s %v", chart.kind, response.Body, header)
		}
	}
	data.exportErr = &errs.Error{Code: "metric_chart_snapshot_unavailable", Status: http.StatusConflict}
	unavailable := sendPanoramaMetricRequest(t, server, http.MethodPost, path, `{"chart":`+testMetricDigestProjectChart+`}`, testToken, http.StatusConflict)
	if unavailable.Header().Get("Content-Disposition") != "" || !strings.Contains(unavailable.Body.String(), `"code":"metric_chart_snapshot_unavailable"`) {
		t.Fatalf("export lost the chart read error: %s", unavailable.Body)
	}
}

func TestMetricDigestOpenAPI(t *testing.T) {
	var document struct {
		Paths      map[string]map[string]yaml.Node
		Components struct {
			Schemas map[string]yaml.Node
		}
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &document); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path, method string
		app          bool
	}{
		{"/open/v1/me/notifications/{notificationId}/metric-digest", "get", false},
		{"/open/v1/metric-charts:export", "post", true},
	} {
		node := document.Paths[test.path][test.method]
		var operation struct {
			Security  []map[string][]string
			Responses map[string]yaml.Node
		}
		if err := node.Decode(&operation); err != nil {
			t.Fatal(err)
		}
		hasApp := false
		for _, scope := range operation.Security {
			if scopes, ok := scope["applicationOAuth"]; ok {
				hasApp = true
				if !slices.Equal(scopes, []string{"work_items:read"}) {
					t.Errorf("%s has unexpected application scopes: %v", test.path, scopes)
				}
			}
		}
		if _, ok := operation.Responses["200"]; !ok || hasApp != test.app {
			t.Errorf("%s has an incorrect read contract", test.path)
		}
	}
	for _, name := range []string{"AutomationSchedule", "AutomationMetricDigestRuleShape", "MemberMetricDigestNotification",
		"NotificationMetricDigest", "NotificationMetricDigestChart", "MetricDigestChartRef", "MetricChartExportInput"} {
		if _, present := document.Components.Schemas[name]; !present {
			t.Errorf("missing OpenAPI schema %s", name)
		}
	}
}
