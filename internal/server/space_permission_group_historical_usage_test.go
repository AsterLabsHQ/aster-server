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

type spacePermissionGroupHistoricalUsageHTTPStore struct {
	applicationHTTPTestStore
	definitionbiz.Repo
	actor   definitionbiz.Actor
	spaceID string
	groupID string
	query   definitionbiz.PermissionGroupHistoricalUsageQuery
	page    definitionbiz.PermissionGroupHistoricalUsagePage
	err     error
	calls   int
}

func (s *spacePermissionGroupHistoricalUsageHTTPStore) SpacePermissionGroupHistoricalUsage(_ context.Context, actor definitionbiz.Actor, spaceID, groupID string,
	query definitionbiz.PermissionGroupHistoricalUsageQuery,
) (definitionbiz.PermissionGroupHistoricalUsagePage, error) {
	s.actor, s.spaceID, s.groupID, s.query = actor, spaceID, groupID, query
	s.calls++
	return s.page, s.err
}

func TestSpacePermissionGroupHistoricalUsageTransport(t *testing.T) {
	const path = "/open/v1/spaces/space-a/permission-groups/group-a/historical-usage"
	const projectQuery = "projectId=project-a"
	data := &spacePermissionGroupHistoricalUsageHTTPStore{
		page: definitionbiz.PermissionGroupHistoricalUsagePage{GroupID: "group-a", ProjectID: "project-a"},
	}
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
	assertError(request(path+"?"+projectQuery, ""), http.StatusUnauthorized, "unauthenticated")
	assertError(request(path+"?"+projectQuery+"&includeAudit=true", oauthTestAccessToken), http.StatusForbidden, "application_operation_forbidden")
	assertError(request(strings.Replace(path, "group-a", "bad!", 1)+"?"+projectQuery, testToken), http.StatusBadRequest, "invalid_path")
	for _, invalid := range []struct{ query, code string }{
		{"", "invalid_project"},
		{"projectId=", "invalid_project"},
		{"projectId=bad%20project", "invalid_project"},
		{"projectId=%ZZ", "invalid_query"},
		{projectQuery + "&projectId=project-b", "invalid_query"},
		{projectQuery + "&limit=1&limit=2", "invalid_query"},
		{projectQuery + "&cursor=a&cursor=b", "invalid_query"},
		{projectQuery + "&includeAudit=true&includeAudit=false", "invalid_query"},
		{projectQuery + "&includeAudit=", "invalid_query"},
		{projectQuery + "&includeAudit", "invalid_query"},
		{projectQuery + "&includeAudit=True", "invalid_query"},
		{projectQuery + "&includeAudit=1", "invalid_query"},
		{projectQuery + "&includeAudit=false%20", "invalid_query"},
		{projectQuery + "&sourceKind=project", "invalid_query"},
		{projectQuery + "&limit=", "invalid_limit"},
		{projectQuery + "&limit=0", "invalid_limit"},
		{projectQuery + "&limit=101", "invalid_limit"},
		{projectQuery + "&limit=1.5", "invalid_limit"},
		{projectQuery + "&cursor=", "invalid_cursor"},
		{projectQuery + "&cursor=" + strings.Repeat("a", 2049), "invalid_cursor"},
	} {
		assertError(request(path+"?"+invalid.query, testToken), http.StatusBadRequest, invalid.code)
	}
	if data.calls != 0 {
		t.Fatalf("malformed or unauthorized requests reached storage: %d calls", data.calls)
	}

	res := request(path+"?"+projectQuery, testToken)
	var page definitionbiz.PermissionGroupHistoricalUsagePage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK ||
		data.query != (definitionbiz.PermissionGroupHistoricalUsageQuery{ProjectID: "project-a", Limit: 20}) ||
		data.spaceID != "space-a" || data.groupID != "group-a" || data.actor.TenantID() != "tenant" ||
		data.actor.MemberID() != "member" || data.actor.RequestID == "" || page.GroupID != "group-a" ||
		page.ProjectID != "project-a" || page.Active || page.Items == nil || len(page.Items) != 0 ||
		!strings.Contains(res.Body.String(), `"currentConfigRevision":0`) {
		t.Fatalf("unpublished project's empty page lost scope or defaults: query=%+v actor=%+v status=%d %s (%v)",
			data.query, data.actor, res.Code, res.Body, err)
	}

	data.page = definitionbiz.PermissionGroupHistoricalUsagePage{
		GroupID: "group-a", ProjectID: "project-a", Active: true, CurrentConfigRevision: 7, NextCursor: "next-a",
		Items: []definitionbiz.PermissionGroupHistoricalReference{
			{Kind: "pinned_form", ConfigRevision: 4, TypeID: "task", FieldID: "estimate", FieldName: "估时", WorkflowID: "standard",
				FormID: "review", FormName: "评审", Permission: "field_read", ActiveRecordCount: 3, ArchivedRecordCount: 1},
			{Kind: "retired_field", ConfigRevision: 4, TypeID: "task", FieldID: "estimate", FieldName: "估时", Permission: "field_write",
				ActiveRecordCount: 4, ArchivedRecordCount: 2, ActivePinnedFormRecordCount: 3, ArchivedPinnedFormRecordCount: 1},
		},
	}
	res = request(path+"?"+projectQuery+"&limit=100&cursor=previous-a&includeAudit=false", testToken)
	page = definitionbiz.PermissionGroupHistoricalUsagePage{}
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK ||
		data.query != (definitionbiz.PermissionGroupHistoricalUsageQuery{ProjectID: "project-a", Limit: 100, Cursor: "previous-a"}) ||
		page.CurrentConfigRevision != 7 || !page.Active || page.NextCursor != "next-a" || len(page.Items) != 2 ||
		page.Items[0] != data.page.Items[0] || page.Items[1] != data.page.Items[1] ||
		strings.Count(res.Body.String(), `"workflowId"`) != 1 || strings.Count(res.Body.String(), `"formId"`) != 1 ||
		strings.Contains(res.Body.String(), `"recordIds"`) || strings.Contains(res.Body.String(), `"values"`) {
		t.Fatalf("historical reference response lost aggregate metadata: query=%+v status=%d %s (%v)", data.query, res.Code, res.Body, err)
	}
	data.page.Items = []definitionbiz.PermissionGroupHistoricalReference{
		{Kind: "audit_pinned_form", ConfigRevision: 3, TypeID: "task", FieldID: "estimate", FieldName: "估时", WorkflowID: "standard",
			FormID: "review", FormName: "评审", Permission: "field_read", ActiveRecordCount: 2, ArchivedRecordCount: 1},
		{Kind: "audit_retired_field", ConfigRevision: 4, TypeID: "task", FieldID: "assessment", FieldName: "评级", Permission: "field_read",
			ActiveRecordCount: 3, ArchivedRecordCount: 2},
	}
	res = request(path+"?"+projectQuery+"&includeAudit=true&cursor=previous-audit", testToken)
	page = definitionbiz.PermissionGroupHistoricalUsagePage{}
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK ||
		data.query != (definitionbiz.PermissionGroupHistoricalUsageQuery{ProjectID: "project-a", Limit: 20, Cursor: "previous-audit", IncludeAudit: true}) ||
		page.NextCursor != "next-a" || len(page.Items) != 2 || page.Items[0] != data.page.Items[0] || page.Items[1] != data.page.Items[1] ||
		strings.Count(res.Body.String(), `"workflowId"`) != 1 || strings.Count(res.Body.String(), `"formId"`) != 1 ||
		strings.Contains(res.Body.String(), `"activePinnedFormRecordCount"`) || strings.Contains(res.Body.String(), `"archivedPinnedFormRecordCount"`) ||
		strings.Contains(res.Body.String(), `"recordId"`) || strings.Contains(res.Body.String(), `"auditEventId"`) ||
		strings.Contains(res.Body.String(), `"values"`) {
		t.Fatalf("audit usage lost reference metadata or exposed private details: query=%+v status=%d %s (%v)", data.query, res.Code, res.Body, err)
	}
	for _, failure := range []errs.Error{
		{Status: http.StatusForbidden, Code: "space_admin_required"},
		{Status: http.StatusForbidden, Code: "project_admin_required"},
		{Status: http.StatusNotFound, Code: "project_not_found"},
		{Status: http.StatusNotFound, Code: "permission_group_not_found"},
		{Status: http.StatusBadRequest, Code: "invalid_cursor"},
	} {
		data.err = &failure
		assertError(request(path+"?"+projectQuery, testToken), failure.Status, failure.Code)
	}
}
