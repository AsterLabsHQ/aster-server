package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
)

const (
	testNotificationChannelID      = "01961409-0ed9-720a-902a-100000000017"
	spaceNotificationChannelsPath  = "/open/v1/spaces/studio/notification-channels"
	spaceNotificationChannelPath   = spaceNotificationChannelsPath + "/" + testNotificationChannelID
	projectNotificationChoicesPath = "/open/v1/projects/delivery/notification-channels"
)

type notificationChannelHTTPStore struct {
	applicationHTTPTestStore
	notificationbiz.Repo
	actor      authz.Subject
	requestID  string
	scopeID    string
	channelID  string
	calls      int
	deletedRev int64
	create     notificationbiz.CreateNotificationChannelInput
	update     notificationbiz.UpdateNotificationChannelInput
	result     notificationbiz.NotificationChannelResult
	choices    []notificationbiz.NotificationChannelChoice
	err        error
}

func (s *notificationChannelHTTPStore) capture(actor authz.Subject, scopeID, channelID string) {
	s.actor, s.scopeID, s.channelID = actor, scopeID, channelID
	s.calls++
}

func (s *notificationChannelHTTPStore) ListSpaceNotificationChannels(_ context.Context, actor authz.Subject,
	spaceID string,
) ([]notificationbiz.NotificationChannel, error) {
	s.capture(actor, spaceID, "")
	if s.result.Channel.ID == "" {
		return nil, s.err
	}
	return []notificationbiz.NotificationChannel{s.result.Channel}, s.err
}

func (s *notificationChannelHTTPStore) GetSpaceNotificationChannel(_ context.Context, actor authz.Subject,
	spaceID, channelID string,
) (notificationbiz.NotificationChannel, error) {
	s.capture(actor, spaceID, channelID)
	return s.result.Channel, s.err
}

func (s *notificationChannelHTTPStore) CreateSpaceNotificationChannel(_ context.Context, actor authz.Subject,
	requestID, spaceID string, input notificationbiz.CreateNotificationChannelInput,
) (notificationbiz.NotificationChannelResult, error) {
	s.capture(actor, spaceID, "")
	s.requestID, s.create = requestID, input
	return s.result, s.err
}

func (s *notificationChannelHTTPStore) UpdateSpaceNotificationChannel(_ context.Context, actor authz.Subject,
	requestID, spaceID, channelID string, input notificationbiz.UpdateNotificationChannelInput,
) (notificationbiz.NotificationChannelResult, error) {
	s.capture(actor, spaceID, channelID)
	s.requestID, s.update = requestID, input
	return s.result, s.err
}

func (s *notificationChannelHTTPStore) DeleteSpaceNotificationChannel(_ context.Context, actor authz.Subject,
	requestID, spaceID, channelID string, revision int64,
) error {
	s.capture(actor, spaceID, channelID)
	s.requestID, s.deletedRev = requestID, revision
	return s.err
}

func (s *notificationChannelHTTPStore) ListProjectNotificationChannels(_ context.Context, actor authz.Subject,
	projectID string,
) ([]notificationbiz.NotificationChannelChoice, error) {
	s.capture(actor, projectID, "")
	return s.choices, s.err
}

func TestNotificationChannelTransport(t *testing.T) {
	const endpoint = "https://push.example.org/receiver-credential"
	const secret = "whsec_initial"
	now := time.Date(2026, time.December, 4, 9, 0, 0, 0, time.UTC)
	channel := notificationbiz.NotificationChannel{
		ID: testNotificationChannelID, SpaceID: "studio", Kind: "webhook", Name: "交付通知", Enabled: true,
		EndpointHost: "push.example.org", SigningConfigured: true, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	data := &notificationChannelHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, spaceNotificationChannelsPath, ""},
		{http.MethodPost, spaceNotificationChannelsPath, `{"name":"交付通知","kind":"webhook","endpointUrl":"` + endpoint + `"}`},
		{http.MethodGet, spaceNotificationChannelPath, ""},
		{http.MethodPatch, spaceNotificationChannelPath, `{"expectedRevision":1,"enabled":false}`},
		{http.MethodDelete, spaceNotificationChannelPath + "?revision=1", ""},
		{http.MethodGet, projectNotificationChoicesPath, ""},
	} {
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, oauthTestAccessToken, http.StatusForbidden)
	}
	if data.calls != 0 {
		t.Fatalf("unauthorized channel requests reached Store: %d calls", data.calls)
	}
	empty := sendPanoramaMetricRequest(t, server, http.MethodGet, spaceNotificationChannelsPath, "", testToken, http.StatusOK)
	if !strings.Contains(empty.Body.String(), `"items":[]`) || data.scopeID != "studio" {
		t.Fatalf("empty channel list or space scope lost: %s", empty.Body)
	}
	data.result = notificationbiz.NotificationChannelResult{Channel: channel, WebhookSecret: secret}
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, spaceNotificationChannelsPath,
		`{"name":"交付通知","kind":"webhook","endpointUrl":"`+endpoint+`"}`, testToken, http.StatusCreated)
	var result notificationbiz.NotificationChannelResult
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil || result != data.result ||
		data.create.EndpointURL != endpoint || data.create.Kind != "webhook" || data.create.Enabled != nil ||
		data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.requestID == "" || data.requestID != created.Header().Get("X-Request-ID") || strings.Contains(created.Body.String(), "receiver-credential") {
		t.Fatalf("channel create lost input/default/secret contract: %v %s", err, created.Body)
	}
	for _, path := range []string{spaceNotificationChannelsPath, spaceNotificationChannelPath} {
		read := sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
		if !strings.Contains(read.Body.String(), `"endpointHost":"push.example.org"`) ||
			strings.Contains(read.Body.String(), "receiver-credential") || strings.Contains(read.Body.String(), secret) {
			t.Fatalf("channel read did not return only redacted data: %s", read.Body)
		}
	}
	data.choices = []notificationbiz.NotificationChannelChoice{{ID: channel.ID, Kind: channel.Kind, Name: channel.Name}}
	choices := sendPanoramaMetricRequest(t, server, http.MethodGet, projectNotificationChoicesPath, "", testToken, http.StatusOK)
	var list itemList[notificationbiz.NotificationChannelChoice]
	if err := json.Unmarshal(choices.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Items[0] != data.choices[0] ||
		data.scopeID != "delivery" || strings.Contains(choices.Body.String(), "endpointHost") || strings.Contains(choices.Body.String(), secret) {
		t.Fatalf("project channel choices lost scope or exposed management metadata: %v %s", err, choices.Body)
	}
	data.result.Channel.Revision++
	data.result.WebhookSecret = ""
	edited := sendPanoramaMetricRequest(t, server, http.MethodPatch, spaceNotificationChannelPath,
		`{"expectedRevision":1,"enabled":false}`, testToken, http.StatusOK)
	if data.update.ExpectedRevision != 1 || data.update.Enabled == nil || *data.update.Enabled ||
		data.update.EndpointURL != nil || data.update.SigningSecret != nil || data.channelID != channel.ID ||
		strings.Contains(edited.Body.String(), "webhookSecret") {
		t.Fatalf("channel edit lost its revision/explicit false or exposed secret: %s %+v", edited.Body, data.update)
	}
	data.result.WebhookSecret = "whsec_rotated"
	rotated := sendPanoramaMetricRequest(t, server, http.MethodPatch, spaceNotificationChannelPath,
		`{"expectedRevision":2,"rotateWebhookSecret":true}`, testToken, http.StatusOK)
	if !data.update.RotateWebhookSecret || data.update.ExpectedRevision != 2 || !strings.Contains(rotated.Body.String(), "whsec_rotated") {
		t.Fatalf("explicit key rotation did not return the new secret: %s", rotated.Body)
	}
	removed := sendPanoramaMetricRequest(t, server, http.MethodDelete, spaceNotificationChannelPath+"?revision=3", "", testToken, http.StatusNoContent)
	if data.deletedRev != 3 || removed.Body.Len() != 0 {
		t.Fatalf("channel deletion did not honor its revision or response: %s", removed.Body)
	}
}

func TestNotificationChannelRejectsInvalidRequests(t *testing.T) {
	data := &notificationChannelHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, path, body, code string }{
		{http.MethodGet, projectNotificationChoicesPath + "?spaceId=other", "", "invalid_query"},
		{http.MethodGet, spaceNotificationChannelsPath + "?includeSecrets=true", "", "invalid_query"},
		{http.MethodGet, spaceNotificationChannelsPath + "/webhook-name", "", "invalid_path"},
		{http.MethodPost, spaceNotificationChannelsPath, `{"name":"a","Name":"b","kind":"webhook"}`, "invalid_json"},
		{http.MethodPost, spaceNotificationChannelsPath, `{"name":"a","kind":"webhook","signingSecret":""}`, "invalid_json"},
		{http.MethodPost, spaceNotificationChannelsPath, `{"endpointUrl":null}`, "invalid_json"},
		{http.MethodPost, spaceNotificationChannelsPath, `{"endpointHost":"other"}`, "invalid_json"},
		{http.MethodPatch, spaceNotificationChannelPath, `{"expectedRevision":2,"kind":"feishu_bot"}`, "invalid_json"},
		{http.MethodPatch, spaceNotificationChannelPath, `{"expectedRevision":2,"enabled":null}`, "invalid_json"},
		{http.MethodPatch, spaceNotificationChannelPath, `{"name":"a"}`, "invalid_revision"},
		{http.MethodPatch, spaceNotificationChannelPath + "?revision=2", `{"expectedRevision":2,"enabled":false}`, "invalid_query"},
		{http.MethodDelete, spaceNotificationChannelPath, "", "invalid_revision"},
		{http.MethodDelete, spaceNotificationChannelPath + "?revision=1&revision=2", "", "invalid_revision"},
		{http.MethodDelete, spaceNotificationChannelPath + "?revision=0", "", "invalid_revision"},
		{http.MethodDelete, spaceNotificationChannelPath + "?revision=2", "{}", "unexpected_request_body"},
	} {
		response := sendPanoramaMetricRequest(t, server, request.method, request.path, request.body, testToken, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"code":"`+request.code+`"`) {
			t.Fatalf("%s %s returned the wrong error: %s", request.method, request.path, response.Body)
		}
	}
	if data.calls != 0 {
		t.Fatalf("invalid channel requests reached Store: %d calls", data.calls)
	}
	data.err = &errs.Error{Status: http.StatusConflict, Code: "stale_revision", Message: "渠道已更新，请刷新后重试"}
	response := sendPanoramaMetricRequest(t, server, http.MethodPatch, spaceNotificationChannelPath,
		`{"expectedRevision":2,"enabled":false}`, testToken, http.StatusConflict)
	if !strings.Contains(response.Body.String(), `"code":"stale_revision"`) {
		t.Fatalf("channel revision conflict did not propagate: %s", response.Body)
	}
	for _, code := range []string{"notification_channel_signing_unavailable", "notification_channel_link_unavailable"} {
		data.err = &errs.Error{Status: http.StatusServiceUnavailable, Code: code, Message: "通知渠道配置不可用"}
		response = sendPanoramaMetricRequest(t, server, http.MethodPost, spaceNotificationChannelsPath,
			`{"name":"机器人","kind":"feishu_bot","endpointUrl":"https://push.example.org/private"}`, testToken, http.StatusServiceUnavailable)
		if !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("channel configuration failure did not propagate: %s", response.Body)
		}
	}
}

func TestFeishuNotificationChannelCredentialsAreWriteOnly(t *testing.T) {
	const endpoint = "https://open.feishu.cn/open-apis/bot/v2/hook/private-token"
	const secret = "signing-credential"
	data := &notificationChannelHTTPStore{result: notificationbiz.NotificationChannelResult{Channel: notificationbiz.NotificationChannel{
		ID: testNotificationChannelID, SpaceID: "studio", Kind: "feishu_bot", Name: "群机器人",
		EndpointHost: "open.feishu.cn", SigningConfigured: true, Revision: 1,
	}}}
	server := testServer(t, data)
	created := sendPanoramaMetricRequest(t, server, http.MethodPost, spaceNotificationChannelsPath,
		`{"name":"群机器人","kind":"feishu_bot","enabled":false,"endpointUrl":"`+endpoint+`","signingSecret":"`+secret+`"}`,
		testToken, http.StatusCreated)
	if data.create.EndpointURL != endpoint || data.create.SigningSecret != secret || data.create.Enabled == nil || *data.create.Enabled ||
		strings.Contains(created.Body.String(), "private-token") || strings.Contains(created.Body.String(), secret) ||
		strings.Contains(created.Body.String(), "webhookSecret") {
		t.Fatalf("Feishu channel request or credential redaction was lost: %s", created.Body)
	}
	sendPanoramaMetricRequest(t, server, http.MethodPatch, spaceNotificationChannelPath,
		`{"expectedRevision":1,"signingSecret":""}`, testToken, http.StatusOK)
	if data.update.SigningSecret == nil || *data.update.SigningSecret != "" || data.update.RotateWebhookSecret {
		t.Fatal("editing a Feishu channel lost the explicit request to clear its secret")
	}
}
