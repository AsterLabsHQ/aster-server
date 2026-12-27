package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

const automationChannelRulePath = "/open/v1/projects/project/automation-rules/rule"

func TestAutomationChannelActionAuthoringJSON(t *testing.T) {
	const trigger = `{"eventType":"work_item.updated","typeId":"task"}`
	const action = `{"kind":"send_channel_message","channelId":"` + testNotificationChannelID + `","notificationTemplate":{"title":"{{workItem.title}}","fields":[{"label":"优先级","fieldId":"priority"}]}}`
	ruleBody := func(action string) string {
		return `{"name":"群通知","installationId":"executor","enabled":true,"trigger":` + trigger + `,"actions":[` + action + "]}"
	}
	data := &deadlineAutomationTestStore{}
	server := testServer(t, data)
	for _, candidate := range []string{
		strings.Replace(action, `"channelId":"`+testNotificationChannelID+`",`, "", 1),
		strings.Replace(action, testNotificationChannelID, "channel-name", 1),
		strings.Replace(action, "720a", "420a", 1),
		strings.Replace(action, `"`+testNotificationChannelID+`"`, "null", 1),
		strings.Replace(action, `"notificationTemplate"`, `"recipients":[{"kind":"creator"}],"notificationTemplate"`, 1),
		strings.Replace(action, `"fields"`, `"unrecognizedField":true,"fields"`, 1),
		strings.Replace(action, "{{workItem.title}}", "{{invalidToken}}", 1),
		strings.Replace(action, automationSendChannelMessage, automationSendNotification, 1),
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPut, automationChannelRulePath, ruleBody(candidate), testToken, http.StatusBadRequest)
		if len(data.rule.Actions) != 0 || !strings.Contains(response.Body.String(), `"invalid_json"`) {
			t.Fatalf("invalid channel action reached Store or used wrong error: %s %s", candidate, response.Body)
		}
	}
	template := `{"id":"group","name":"群通知","trigger":` + trigger + `,"actions":[` + action + "]}"
	for _, route := range []struct{ path, prefix string }{
		{"/open/v1/projects/project/configuration", `{"revision":2`},
		{"/open/v1/templates/configured/draft", `{"name":"项目模板","draftRevision":1`},
	} {
		response := sendPanoramaMetricRequest(t, server, http.MethodPut, route.path, route.prefix+`,"automationTemplates":[`+template+"]}", testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"invalid_json"`) {
			t.Fatalf("portable configuration accepted a space channel: %s %s", route.path, response.Body)
		}
	}
	sendPanoramaMetricRequest(t, server, http.MethodPut, automationChannelRulePath, ruleBody(action), testToken, http.StatusOK)
	if len(data.rule.Actions) != 1 {
		t.Fatalf("expected one channel action, got %+v", data.rule.Actions)
	}
	got := data.rule.Actions[0]
	if got.Kind != automationSendChannelMessage || got.ChannelID != testNotificationChannelID || got.Recipients != nil ||
		got.NotificationTemplate == nil || got.NotificationTemplate.Title != "{{workItem.title}}" ||
		len(got.NotificationTemplate.Fields) != 1 || got.NotificationTemplate.Fields[0].FieldID != "priority" {
		t.Fatalf("valid channel rule did not preserve its channel or template: %+v", got)
	}
}

type channelAutomationHTTPStore struct {
	deadlineAutomationTestStore
	runs automationmodel.AutomationRunPage
}

func (s *channelAutomationHTTPStore) ListAutomationRuns(_ context.Context, _ authz.Subject, _ string, _, _ string, _ automationmodel.RecordPageQuery) (automationmodel.AutomationRunPage, error) {
	return s.runs, nil
}

func TestAutomationChannelPreviewAndReceiptTransport(t *testing.T) {
	processed := time.Date(2026, time.December, 4, 9, 0, 0, 0, time.UTC)
	finished := processed.Add(time.Minute)
	receipt := notificationmodel.NotificationChannelDeliveryReceipt{
		ID: "delivery", ChannelID: testNotificationChannelID, ChannelKind: "webhook", Status: "failed",
		AttemptCount: 10, CreatedAt: processed, FinishedAt: &finished, FailureReason: "retry_limit_reached", LastStatusCode: 503,
	}
	data := &channelAutomationHTTPStore{runs: automationmodel.AutomationRunPage{Items: []automationmodel.AutomationRun{{
		ID: "run", RuleID: "rule", RuleRevision: 2, EventID: "event", SourceRecordID: httpTestRecordID,
		Status: "succeeded", ProcessedAt: processed, ChannelDelivery: &receipt,
	}}}}
	data.previewResult = automationmodel.AutomationPreview{
		RuleID: "rule", RuleRevision: 2, EventID: "event", SourceRecordID: httpTestRecordID,
		ActionKind: automationSendChannelMessage, Status: "failed", ReasonCode: "automation_notification_channel_unavailable",
	}
	server := testServer(t, data)
	preview := sendPanoramaMetricRequest(t, server, http.MethodPost, automationChannelRulePath+":preview",
		`{"eventId":"event","expectedRevision":2}`, testToken, http.StatusOK)
	var trial automationmodel.AutomationPreview
	if err := json.Unmarshal(preview.Body.Bytes(), &trial); err != nil || trial.ActionKind != automationSendChannelMessage ||
		trial.Status != "failed" || trial.ReasonCode != data.previewResult.ReasonCode || data.preview.EventID != "event" {
		t.Fatalf("channel trial lost its result: %v %s", err, preview.Body)
	}
	result := sendPanoramaMetricRequest(t, server, http.MethodGet, automationChannelRulePath+"/runs", "", testToken, http.StatusOK)
	var page automationmodel.AutomationRunPage
	if err := json.Unmarshal(result.Body.Bytes(), &page); err != nil || len(page.Items) != 1 ||
		page.Items[0].Status != "succeeded" || !reflect.DeepEqual(page.Items[0].ChannelDelivery, &receipt) ||
		strings.Contains(result.Body.String(), "endpointUrl") || strings.Contains(result.Body.String(), "signingSecret") {
		t.Fatalf("run receipt lost/redacted the wrong fields: %v %s", err, result.Body)
	}
}
