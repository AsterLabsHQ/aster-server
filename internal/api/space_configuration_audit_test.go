package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

type spaceConfigurationAuditHTTPStore struct {
	applicationHTTPTestStore
	actor   store.Principal
	spaceID string
	eventID string
	query   store.SpaceConfigurationAuditQuery
	page    store.SpaceConfigurationAuditPage
	event   store.SpaceConfigurationAuditDetail
	err     error
	calls   int
}

func (s *spaceConfigurationAuditHTTPStore) SpaceConfigurationAudit(_ context.Context, actor store.Principal, spaceID string,
	query store.SpaceConfigurationAuditQuery) (store.SpaceConfigurationAuditPage, error) {
	s.actor, s.spaceID, s.query = actor, spaceID, query
	s.calls++
	return s.page, s.err
}

func (s *spaceConfigurationAuditHTTPStore) SpaceConfigurationAuditEvent(_ context.Context, actor store.Principal, spaceID, eventID string,
) (store.SpaceConfigurationAuditDetail, error) {
	s.actor, s.spaceID, s.eventID = actor, spaceID, eventID
	s.calls++
	return s.event, s.err
}

func TestSpaceConfigurationAuditTransport(t *testing.T) {
	const path = "/open/v1/spaces/space-a/configuration-audit"
	const eventPath = path + "/event-a"
	data := &spaceConfigurationAuditHTTPStore{}
	server := testServer(t, data, false)
	request := func(path, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s missing no-store: %d %s", path, res.Code, res.Body)
		}
		return res
	}
	assertError := func(res *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if res.Code != status || !strings.Contains(res.Body.String(), `"`+code+`"`) {
			t.Fatalf("expected %d %s, got %d %s", status, code, res.Code, res.Body)
		}
	}
	for _, target := range []string{path, eventPath} {
		assertError(request(target, ""), http.StatusUnauthorized, "unauthenticated")
		assertError(request(target, oauthTestAccessToken), http.StatusForbidden, "application_operation_forbidden")
	}
	badQueries := []struct{ query, code string }{
		{"limit=1&limit=2", "invalid_query"},
		{"eventType=space.config_published&eventType=space.config_published", "invalid_query"},
		{"actorMemberId=local&actorMemberId=other", "invalid_query"},
		{"cursor=a&cursor=b", "invalid_query"},
		{"from=2026-11-27T00:00:00Z&from=2026-11-28T00:00:00Z", "invalid_query"},
		{"actorId=local", "invalid_query"},
		{"eventType=%ZZ", "invalid_query"},
		{"limit=0", "invalid_limit"},
		{"limit=101", "invalid_limit"},
		{"limit=fifty", "invalid_limit"},
		{"cursor=" + strings.Repeat("c", 513), "invalid_query"},
		{"cursor=", "invalid_cursor"},
		{"eventType=", "invalid_space_configuration_audit_filter"},
		{"eventType=space%20config", "invalid_space_configuration_audit_filter"},
		{"actorMemberId=", "invalid_space_configuration_audit_filter"},
		{"actorMemberId=user%2Fname", "invalid_space_configuration_audit_filter"},
		{"from=2026-11-27", "invalid_space_configuration_audit_time_range"},
		{"from=2026-11-27T0:00:00Z", "invalid_space_configuration_audit_time_range"},
		{"from=2026-11-27T00:00:00,123Z", "invalid_space_configuration_audit_time_range"},
		{"from=2026-11-27T00:00:00%2B24:00", "invalid_space_configuration_audit_time_range"},
		{"from=2026-02-30T00:00:00Z", "invalid_space_configuration_audit_time_range"},
		{"from=2026-11-27T00:00:00Z&to=2026-11-27T08:00:00%2B08:00", "invalid_space_configuration_audit_time_range"},
		{"from=2026-11-27T01:00:00Z&to=2026-11-27T00:00:00Z", "invalid_space_configuration_audit_time_range"},
	}
	for _, bad := range badQueries {
		assertError(request(path+"?"+bad.query, testToken), http.StatusBadRequest, bad.code)
	}
	assertError(request(eventPath+"?limit=1", testToken), http.StatusBadRequest, "invalid_query")
	if data.calls != 0 {
		t.Fatalf("malformed or unauthorized requests reached the Store: calls=%d", data.calls)
	}
	res := request(path, testToken)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` || data.query.Limit != 50 || data.query.From != nil ||
		data.query.To != nil || data.spaceID != "space-a" || data.actor.MemberID != "member" || data.actor.RequestID == "" {
		t.Fatalf("default list was not normalized or scoped: query=%+v actor=%+v status=%d %s", data.query, data.actor, res.Code, res.Body)
	}
	data.err = &store.Error{Status: http.StatusForbidden, Code: "space_admin_required", Message: "需要空间管理员权限"}
	assertError(request(path, testToken), http.StatusForbidden, "space_admin_required")
	assertError(request(eventPath, testToken), http.StatusForbidden, "space_admin_required")
	data.err = &store.Error{Status: http.StatusBadRequest, Code: "invalid_cursor", Message: "分页标识无效"}
	assertError(request(path+"?cursor=malformed-coordinate", testToken), http.StatusBadRequest, "invalid_cursor")
	data.err = &store.Error{Status: http.StatusNotFound, Code: "space_configuration_audit_event_not_found", Message: "审计事件不存在或不可访问"}
	assertError(request(eventPath, testToken), http.StatusNotFound, "space_configuration_audit_event_not_found")
	data.err = nil
	wantFrom := time.Date(2026, 11, 27, 5, 55, 14, 123456789, time.UTC)
	wantTo := time.Date(2026, 11, 27, 5, 56, 14, 0, time.UTC)
	filters := url.Values{
		"limit": {"100"}, "cursor": {"cursor-b"}, "eventType": {"space.config_published"}, "actorMemberId": {"local"},
		"from": {"2026-11-27T13:55:14.123456789+08:00"}, "to": {"2026-11-27T05:56:14Z"},
	}
	summary := store.SpaceConfigurationAuditEntry{
		ID: "event-a", Type: "space.config_published", OccurredAt: wantFrom, ReleaseRevision: 3,
		Actor:    store.SpaceConfigurationAuditActor{Kind: "member", MemberID: "local", Name: "管理员"},
		Resource: &store.SpaceConfigurationAuditResource{Type: "space_config", ID: "space-a", Revision: 3},
	}
	data.page = store.SpaceConfigurationAuditPage{Items: []store.SpaceConfigurationAuditEntry{summary}, NextCursor: "next-b"}
	res = request(path+"?"+filters.Encode(), testToken)
	if res.Code != http.StatusOK || data.query.Limit != 100 || data.query.Cursor != "cursor-b" || data.query.EventType != "space.config_published" ||
		data.query.ActorMemberID != "local" || data.query.From == nil || *data.query.From != wantFrom || data.query.To == nil || *data.query.To != wantTo ||
		!strings.Contains(res.Body.String(), `"nextCursor":"next-b"`) || strings.Contains(res.Body.String(), `"details"`) {
		t.Fatalf("list changed filters, UTC bounds, or summary contract: %+v status=%d %s", data.query, res.Code, res.Body)
	}
	mirrored := summary
	mirrored.Actor = store.SpaceConfigurationAuditActor{Kind: "cross_space"}
	data.event = store.SpaceConfigurationAuditDetail{SpaceConfigurationAuditEntry: mirrored, Details: map[string]any{"revision": 3}}
	res = request(eventPath, testToken)
	var detail store.SpaceConfigurationAuditDetail
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.spaceID != "space-a" || data.eventID != "event-a" || detail.ID != "event-a" ||
		detail.Actor.Kind != "cross_space" || strings.Contains(res.Body.String(), `"memberId"`) || detail.Details["revision"] != float64(3) {
		t.Fatalf("detail lost scope, projection, or withheld actor: %+v status=%d %s", data, res.Code, res.Body)
	}
}
