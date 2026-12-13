package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type projectConfigurationAuditHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor     definitionbiz.Actor
	projectID string
	eventID   string
	query     definitionbiz.ProjectConfigurationAuditQuery
	page      definitionbiz.ProjectConfigurationAuditPage
	detail    definitionbiz.ProjectConfigurationAuditDetail
	err       error
	calls     int
}

func (s *projectConfigurationAuditHTTPStore) ProjectConfigurationAudit(_ context.Context, actor definitionbiz.Actor, projectID string,
	query definitionbiz.ProjectConfigurationAuditQuery,
) (definitionbiz.ProjectConfigurationAuditPage, error) {
	s.actor, s.projectID, s.query = actor, projectID, query
	s.calls++
	return s.page, s.err
}

func (s *projectConfigurationAuditHTTPStore) ProjectConfigurationAuditEvent(_ context.Context, actor definitionbiz.Actor, projectID, eventID string,
) (definitionbiz.ProjectConfigurationAuditDetail, error) {
	s.actor, s.projectID, s.eventID = actor, projectID, eventID
	s.calls++
	return s.detail, s.err
}

func TestProjectConfigurationAuditTransport(t *testing.T) {
	const listPath = "/open/v1/projects/project-a/configuration-audit"
	const detailPath = listPath + "/audit-event-a"
	data := &projectConfigurationAuditHTTPStore{}
	server := testServer(t, data)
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
	for _, path := range []string{listPath, detailPath} {
		assertError(request(path, ""), http.StatusUnauthorized, "unauthenticated")
		assertError(request(path, oauthTestAccessToken), http.StatusForbidden, "application_operation_forbidden")
	}
	for _, bad := range []struct{ query, code string }{
		{"limit=1&limit=2", "invalid_query"},
		{"unknown=member", "invalid_query"},
		{"actorMemberId=%ZZ", "invalid_query"},
		{"limit=101", "invalid_limit"},
		{"cursor=", "invalid_cursor"},
		{"eventType=", "invalid_project_configuration_audit_filter"},
		{"actorMemberId=space%2Fmember", "invalid_project_configuration_audit_filter"},
		{"from=2026-11-27", "invalid_project_configuration_audit_time_range"},
		{"from=2026-11-27T00:00:00Z&to=2026-11-27T08:00:00%2B08:00", "invalid_project_configuration_audit_time_range"},
	} {
		assertError(request(listPath+"?"+bad.query, testToken), http.StatusBadRequest, bad.code)
	}
	assertError(request(detailPath+"?limit=1", testToken), http.StatusBadRequest, "invalid_query")
	if data.calls != 0 {
		t.Fatalf("malformed or unauthorized requests reached the Store: calls=%d", data.calls)
	}
	res := request(listPath, testToken)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.projectID != "project-a" || data.query.Limit != 50 || data.actor.MemberID() != "member" || data.actor.RequestID == "" {
		t.Fatalf("default audit request was not scoped or normalized: query=%+v actor=%+v status=%d %s", data.query, data.actor, res.Code, res.Body)
	}
	data.err = &errs.Error{Status: http.StatusForbidden, Code: "project_admin_required", Message: "需要项目管理员权限"}
	assertError(request(listPath, testToken), http.StatusForbidden, "project_admin_required")
	assertError(request(detailPath, testToken), http.StatusForbidden, "project_admin_required")
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "project_configuration_audit_event_not_found", Message: "审计事件不存在或不可访问"}
	assertError(request(detailPath, testToken), http.StatusNotFound, "project_configuration_audit_event_not_found")
	data.err = nil

	from := time.Date(2026, 11, 27, 5, 55, 14, 123456789, time.UTC)
	to := time.Date(2026, 11, 27, 5, 56, 14, 0, time.UTC)
	filters := url.Values{
		"limit": {"10"}, "cursor": {"audit-cursor"}, "eventType": {"project.config_published"},
		"actorMemberId": {"admin-a"}, "from": {"2026-11-27T13:55:14.123456789+08:00"}, "to": {"2026-11-27T05:56:14Z"},
	}
	entry := definitionbiz.ProjectConfigurationAuditEntry{
		ID: "audit-event-a", Type: "project.config_published", OccurredAt: from,
		Actor:    definitionbiz.SpaceAuditActor{Kind: "member", MemberID: "admin-a", Name: "管理员"},
		Resource: definitionbiz.SpaceAuditResource{Type: "project_config", ID: "project-a", Revision: 3},
	}
	data.page = definitionbiz.ProjectConfigurationAuditPage{Items: []definitionbiz.ProjectConfigurationAuditEntry{entry}, NextCursor: "next-a"}
	res = request(listPath+"?"+filters.Encode(), testToken)
	var page definitionbiz.ProjectConfigurationAuditPage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.query.Limit != 10 || data.query.Cursor != "audit-cursor" ||
		data.query.EventType != entry.Type || data.query.ActorMemberID != "admin-a" ||
		data.query.From == nil || *data.query.From != from || data.query.To == nil || *data.query.To != to ||
		page.NextCursor != "next-a" || len(page.Items) != 1 || page.Items[0].Resource != entry.Resource ||
		strings.Contains(res.Body.String(), `"details"`) {
		t.Fatalf("list lost the filter or summary contract: query=%+v status=%d %s", data.query, res.Code, res.Body)
	}
	entry.Actor = definitionbiz.SpaceAuditActor{Kind: "system"}
	data.detail = definitionbiz.ProjectConfigurationAuditDetail{ProjectConfigurationAuditEntry: entry, Details: map[string]any{"revision": 3}}
	res = request(detailPath, testToken)
	var detail definitionbiz.ProjectConfigurationAuditDetail
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || data.projectID != "project-a" || data.eventID != entry.ID ||
		detail.ID != entry.ID || detail.Resource != entry.Resource || detail.Actor.Kind != "system" ||
		strings.Contains(res.Body.String(), `"memberId"`) || detail.Details["revision"] != float64(3) {
		t.Fatalf("detail lost audit ID, system actor or projected metadata: %+v status=%d %s", detail, res.Code, res.Body)
	}
}
