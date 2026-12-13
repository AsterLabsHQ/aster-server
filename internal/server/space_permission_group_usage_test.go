package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type spacePermissionGroupUsageHTTPStore struct {
	applicationHTTPTestStore
	definitionbiz.Repo
	actor   definitionbiz.Actor
	spaceID string
	groupID string
	query   definitionbiz.PermissionGroupUsageQuery
	page    definitionbiz.PermissionGroupUsagePage
	err     error
	calls   int
}

func (s *spacePermissionGroupUsageHTTPStore) SpacePermissionGroupUsage(_ context.Context, actor definitionbiz.Actor, spaceID, groupID string,
	query definitionbiz.PermissionGroupUsageQuery,
) (definitionbiz.PermissionGroupUsagePage, error) {
	s.actor, s.spaceID, s.groupID, s.query = actor, spaceID, groupID, query
	s.calls++
	return s.page, s.err
}

func TestSpacePermissionGroupUsageTransport(t *testing.T) {
	const path = "/open/v1/spaces/space-a/permission-groups/group-a/usage"
	data := &spacePermissionGroupUsageHTTPStore{page: definitionbiz.PermissionGroupUsagePage{GroupID: "group-a", NextCursor: "next-a"}}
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
			t.Fatalf("%s omitted no-store: %d %s", path, res.Code, res.Body)
		}
		return res
	}
	assertError := func(res *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if res.Code != status || !strings.Contains(res.Body.String(), `"`+code+`"`) {
			t.Fatalf("expected %d %s, got %d %s", status, code, res.Code, res.Body)
		}
	}
	assertError(request(path, ""), http.StatusUnauthorized, "unauthenticated")
	assertError(request(path, oauthTestAccessToken), http.StatusForbidden, "application_operation_forbidden")
	assertError(request(strings.Replace(path, "group-a", "bad!", 1), testToken), http.StatusBadRequest, "invalid_path")
	for _, bad := range []struct{ query, code string }{
		{"sourceKind=project&sourceKind=template", "invalid_query"},
		{"limit=1&limit=2", "invalid_query"},
		{"cursor=a&cursor=b", "invalid_query"},
		{"state=current", "invalid_query"},
		{"sourceKind=%ZZ", "invalid_query"},
		{"sourceKind=", "invalid_permission_group_usage_filter"},
		{"sourceKind=Project", "invalid_permission_group_usage_filter"},
		{"sourceKind=tenant", "invalid_permission_group_usage_filter"},
		{"sourceKind=space", "invalid_permission_group_usage_filter"},
		{"limit=", "invalid_limit"},
		{"limit=0", "invalid_limit"},
		{"limit=51", "invalid_limit"},
		{"limit=1.5", "invalid_limit"},
		{"cursor=", "invalid_cursor"},
		{"cursor=" + strings.Repeat("x", 513), "invalid_cursor"},
	} {
		assertError(request(path+"?"+bad.query, testToken), http.StatusBadRequest, bad.code)
	}
	if data.calls != 0 {
		t.Fatalf("malformed or unauthorized request reached storage: %d calls", data.calls)
	}

	res := request(path, testToken)
	var page definitionbiz.PermissionGroupUsagePage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK ||
		data.query != (definitionbiz.PermissionGroupUsageQuery{Limit: 20}) || data.spaceID != "space-a" || data.groupID != "group-a" ||
		data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID == "" ||
		page.GroupID != "group-a" || page.Active || page.Items == nil || len(page.Items) != 0 || page.NextCursor != "next-a" {
		t.Fatalf("inactive group sparse page lost count, scope or cursor: query=%+v actor=%+v status=%d %s (%v)",
			data.query, data.actor, res.Code, res.Body, err)
	}
	for _, kind := range []string{"project", "template"} {
		res = request(path+"?sourceKind="+kind+"&limit=1&cursor=next-a", testToken)
		if res.Code != http.StatusOK || data.query != (definitionbiz.PermissionGroupUsageQuery{SourceKind: kind, Limit: 1, Cursor: "next-a"}) {
			t.Fatalf("source filter or continuation was not forwarded: query=%+v status=%d %s", data.query, res.Code, res.Body)
		}
	}

	data.page = definitionbiz.PermissionGroupUsagePage{
		GroupID: "group-a", Active: true,
		Items: []definitionbiz.PermissionGroupUsageSource{{
			Kind: "project", ID: "project-a", Name: "交付项目", State: "current", Revision: 7,
			References: []definitionbiz.PermissionGroupUsageReference{
				{TypeID: "task", TypeName: "任务", TargetKind: "field", TargetID: "estimate", TargetName: "估时", Permission: "field_write"},
				{TargetKind: "module", TargetID: "overview", TargetName: "总览", Permission: "module_visibility"},
			},
		}},
	}
	res = request(path+"?sourceKind=project&limit=50", testToken)
	page = definitionbiz.PermissionGroupUsagePage{}
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK || data.query.Limit != 50 ||
		!page.Active || len(page.Items) != 1 || page.Items[0].ID != "project-a" || page.Items[0].State != "current" || page.Items[0].Revision != 7 ||
		len(page.Items[0].References) != 2 || page.Items[0].References[0].TypeID != "task" ||
		page.Items[0].References[0].Permission != "field_write" || page.Items[0].References[1].TargetID != "overview" ||
		page.Items[0].References[1].Permission != "module_visibility" || strings.Contains(res.Body.String(), `"memberIds"`) ||
		strings.Contains(res.Body.String(), `"nextCursor"`) || strings.Count(res.Body.String(), `"typeId"`) != 1 {
		t.Fatalf("usage response lost configuration locations or included unrelated metadata: %d %s (%v)", res.Code, res.Body, err)
	}
	data.err = &errs.Error{Status: http.StatusForbidden, Code: "space_admin_required"}
	assertError(request(path, testToken), http.StatusForbidden, "space_admin_required")
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "permission_group_not_found"}
	assertError(request(path, testToken), http.StatusNotFound, "permission_group_not_found")
	data.err = &errs.Error{Status: http.StatusBadRequest, Code: "invalid_cursor"}
	assertError(request(path+"?cursor=wrong-scope", testToken), http.StatusBadRequest, "invalid_cursor")
}
