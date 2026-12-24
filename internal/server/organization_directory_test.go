package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const (
	organizationDirectoryPath        = "/open/v1/tenant/organization-directory"
	organizationDepartmentSearchPath = "/open/v1/spaces/space-a/user-group-departments"
	testOrganizationDepartmentID     = "01936358-1096-7b9a-a547-e7c5e983991a"
)

type organizationDefinitionTestService = definitionbiz.Repo

type organizationDirectoryHTTPStore struct {
	applicationHTTPTestStore
	identitybiz.Repo
	organizationDefinitionTestService
	input         identitybiz.OrganizationDirectoryInput
	reporting     []identitybiz.OrganizationReportingLine
	searchSpace   string
	searchName    string
	searchPartial bool
	readCalls     int
	replaceCalls  int
	searchCalls   int
}

func (s *organizationDirectoryHTTPStore) OrganizationDirectory(_ context.Context, actor authz.Subject) (identitybiz.OrganizationDirectory, error) {
	s.actor = testworld.Actor{TenantID: actor.TenantID(), MemberID: actor.MemberID()}
	s.readCalls++
	return identitybiz.OrganizationDirectory{Departments: []identitybiz.OrganizationDepartment{}, ReportingLines: s.reportingLines()}, nil
}

func (s *organizationDirectoryHTTPStore) ReplaceOrganizationDirectory(_ context.Context, actor authz.Subject, requestID string, input identitybiz.OrganizationDirectoryInput) (identitybiz.OrganizationDirectory, error) {
	s.actor, s.input = testworld.Actor{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: requestID}, input
	s.replaceCalls++
	if input.ReportingLines != nil {
		s.reporting = *input.ReportingLines
	}
	return identitybiz.OrganizationDirectory{
		Revision: input.Revision + 1,
		Departments: []identitybiz.OrganizationDepartment{
			{ID: testOrganizationDepartmentID, Key: "review", Name: "审核", ParentKey: "production", MemberIDs: []string{}},
		},
		ReportingLines: s.reportingLines(),
	}, nil
}

func (s *organizationDirectoryHTTPStore) reportingLines() []identitybiz.OrganizationReportingLine {
	if s.reporting == nil {
		return []identitybiz.OrganizationReportingLine{}
	}
	return s.reporting
}

func (s *organizationDirectoryHTTPStore) SearchSpacePermissionGroupDepartments(_ context.Context, actor definitionbiz.Actor, spaceID string, query definitionbiz.OrganizationDepartmentQuery) ([]definitionbiz.OrganizationDepartmentOption, error) {
	s.actor = testworld.Actor{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	s.searchSpace, s.searchName, s.searchPartial = spaceID, query.Name, query.Partial
	s.searchCalls++
	if query.Name == "审核" {
		return []definitionbiz.OrganizationDepartmentOption{{ID: testOrganizationDepartmentID, Key: "review", Name: "审核", ParentKey: "production"}}, nil
	}
	return nil, nil
}

func doOrganizationDirectoryRequest(server http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	result := httptest.NewRecorder()
	server.ServeHTTP(result, request)
	return result
}

func TestOrganizationDirectoryTransport(t *testing.T) {
	data := &organizationDirectoryHTTPStore{}
	server := testServer(t, data)
	const replace = `{"revision":0,"departments":[{"key":"production","name":"制作","active":true,"memberIds":["member"]},{"key":"review","name":"审核","parentKey":"production","active":false,"memberIds":[]}]}`
	search := organizationDepartmentSearchPath + "?name=" + url.QueryEscape(" 审核 ")
	for _, target := range []struct{ method, path, body string }{
		{http.MethodGet, organizationDirectoryPath, ""},
		{http.MethodPut, organizationDirectoryPath, replace},
		{http.MethodGet, search, ""},
	} {
		for _, auth := range []struct {
			token string
			code  int
		}{{"", http.StatusUnauthorized}, {oauthTestAccessToken, http.StatusForbidden}} {
			result := doOrganizationDirectoryRequest(server, target.method, target.path, auth.token, target.body)
			if result.Code != auth.code {
				t.Fatalf("%s %s accepted unexpected identity: %d %s", target.method, target.path, result.Code, result.Body)
			}
		}
	}
	if data.readCalls != 0 || data.replaceCalls != 0 || data.searchCalls != 0 {
		t.Fatalf("an unauthorized request reached the directory store: %+v", data)
	}
	read := doOrganizationDirectoryRequest(server, http.MethodGet, organizationDirectoryPath, testToken, "")
	if read.Code != http.StatusOK || read.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(read.Body.String(), `"revision":0,"departments":[],"reportingLines":[]`) {
		t.Fatalf("empty directory: HTTP %d %s", read.Code, read.Body)
	}
	updated := doOrganizationDirectoryRequest(server, http.MethodPut, organizationDirectoryPath, testToken, replace)
	if updated.Code != http.StatusOK || updated.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(updated.Body.String(), testOrganizationDepartmentID) || data.input.Revision != 0 ||
		len(data.input.Departments) != 2 || data.input.Departments[1].Active ||
		data.input.Departments[1].ParentKey != "production" || data.input.Departments[1].MemberIDs == nil {
		t.Fatalf("replacement lost authored identity or explicit false/empty: %+v, HTTP %d %s", data.input, updated.Code, updated.Body)
	}
	found := doOrganizationDirectoryRequest(server, http.MethodGet, search, testToken, "")
	if found.Code != http.StatusOK || found.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(found.Body.String(), testOrganizationDepartmentID) || strings.Contains(found.Body.String(), `"memberIds"`) ||
		data.searchSpace != "space-a" || data.searchName != "审核" || data.actor.TenantID != "tenant" || data.actor.MemberID != "member" {
		t.Fatalf("space department lookup: HTTP %d %s, request %+v", found.Code, found.Body, data)
	}
	exact := data.searchPartial
	if part := doOrganizationDirectoryRequest(server, http.MethodGet, organizationDepartmentSearchPath+"?search="+url.QueryEscape("审核"), testToken, ""); part.Code != http.StatusOK || exact || !data.searchPartial {
		t.Fatalf("search by a part of the name: HTTP %d %s, %+v", part.Code, part.Body, data)
	}
	empty := doOrganizationDirectoryRequest(server, http.MethodGet, organizationDepartmentSearchPath+"?name=Other", testToken, "")
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), `"items":[]`) {
		t.Fatalf("no-match department lookup: HTTP %d %s", empty.Code, empty.Body)
	}
}

func TestOrganizationDirectoryReportingLinesTransport(t *testing.T) {
	data := &organizationDirectoryHTTPStore{}
	server := testServer(t, data)
	const pair = `[{"memberId":"member-a","managerId":"manager-a"}]`
	empty := []identitybiz.OrganizationReportingLine{}
	clearBody, err := json.Marshal(identitybiz.OrganizationDirectoryInput{
		Revision: 2, Departments: []identitybiz.OrganizationDepartmentInput{}, ReportingLines: &empty,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, trial := range []struct {
		body, output string
		omitted      bool
		count        int
	}{
		{`{"revision":0,"departments":[],"reportingLines":` + pair + `}`, pair, false, 1},
		{`{"revision":1,"departments":[]}`, pair, true, 0},
		{string(clearBody), `[]`, false, 0},
	} {
		result := doOrganizationDirectoryRequest(server, http.MethodPut, organizationDirectoryPath, testToken, trial.body)
		if result.Code != http.StatusOK || result.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(result.Body.String(), `"reportingLines":`+trial.output) ||
			(data.input.ReportingLines == nil) != trial.omitted ||
			(data.input.ReportingLines != nil && len(*data.input.ReportingLines) != trial.count) {
			t.Fatalf("reporting line update lost omission or array presence: HTTP %d %s, input=%+v", result.Code, result.Body, data.input)
		}
	}
	read := doOrganizationDirectoryRequest(server, http.MethodGet, organizationDirectoryPath, testToken, "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"reportingLines":[]`) {
		t.Fatalf("empty reporting lines were not returned as an array: HTTP %d %s", read.Code, read.Body)
	}
}

func TestOrganizationDirectoryRejectsInvalidShape(t *testing.T) {
	data := &organizationDirectoryHTTPStore{}
	server := testServer(t, data)
	for _, body := range []string{
		`{"departments":[]}`,
		`{"revision":null,"departments":[]}`,
		`{"revision":0,"departments":null}`,
		`{"revision":0,"departments":[{"key":"d","name":"A","memberIds":[]}]}`,
		`{"revision":0,"departments":[{"key":"d","name":"A","active":false}]}`,
		`{"revision":0,"departments":[{"key":"d","name":"A","active":null,"memberIds":[]}]}`,
		`{"revision":0,"departments":[{"key":"d","name":"A","active":false,"memberIds":null}]}`,
		`{"revision":0,"departments":[{"key":"d","name":"A","active":false,"memberIds":[],"id":"client-id"}]}`,
		`{"revision":0,"departments":[{"key":"d","name":"A","active":false,"active":true,"memberIds":[]}]}`,
		`{"revision":0,"departments":[],"reportingLines":null}`,
		`{"revision":0,"departments":[],"reportingLines":{}}`,
		`{"revision":0,"departments":[],"reportingLines":[null]}`,
		`{"revision":0,"departments":[],"reportingLines":[{"memberId":"member-a"}]}`,
		`{"revision":0,"departments":[],"reportingLines":[{"memberId":"member-a","managerId":null}]}`,
		`{"revision":0,"departments":[],"reportingLines":[{"memberId":"member-a","managerId":"manager-a","departmentId":"other"}]}`,
		`{"revision":0,"departments":[],"reportingLines":[{"memberId":"member-a","managerId":"manager-a","managerId":"manager-b"}]}`,
		`{"revision":0,"departments":[],"reportingLines":[],"reportingLines":[]}`,
	} {
		result := doOrganizationDirectoryRequest(server, http.MethodPut, organizationDirectoryPath, testToken, body)
		if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("%s: HTTP %d %s", body, result.Code, result.Body)
		}
	}
	for _, query := range []string{"", "?name=", "?name=%20", "?name=One&name=Two", "?name=One&q=Two", "?search=", "?name=One&search=Two", "?name=%00", "?name=%ff", "?name=" + strings.Repeat("a", 121)} {
		result := doOrganizationDirectoryRequest(server, http.MethodGet, organizationDepartmentSearchPath+query, testToken, "")
		if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), `"code":"invalid_organization_department_name"`) {
			t.Fatalf("%q: HTTP %d %s", query, result.Code, result.Body)
		}
	}
	if data.replaceCalls != 0 || data.searchCalls != 0 {
		t.Fatal("invalid directory requests reached the store")
	}
}

type organizationGroupHTTPStore struct {
	applicationHTTPTestStore
	identitybiz.Repo
	organizationDefinitionTestService
	spaceID string
	depts   *[]string
	calls   int
}

func (s *organizationGroupHTTPStore) permissionGroup(spaceID string, ids *[]string) identitymodel.TenantPermissionGroup {
	s.spaceID, s.depts = spaceID, ids
	s.calls++
	result := identitymodel.TenantPermissionGroup{MemberIDs: []string{}}
	if ids != nil {
		result.DepartmentIDs = *ids
	}
	return result
}

func (s *organizationGroupHTTPStore) CreateTenantPermissionGroup(_ context.Context, _ authz.Subject, _ string, input identitymodel.CreateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	return s.permissionGroup("", input.DepartmentIDs), nil
}

func (s *organizationGroupHTTPStore) UpdateTenantPermissionGroup(_ context.Context, _ authz.Subject, _, _ string, input identitymodel.UpdateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	return s.permissionGroup("", input.DepartmentIDs), nil
}

func (s *organizationGroupHTTPStore) CreateSpaceUserGroup(_ context.Context, _ definitionbiz.Actor, spaceID string, input identitymodel.CreateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	return s.permissionGroup(spaceID, input.DepartmentIDs), nil
}

func (s *organizationGroupHTTPStore) UpdateSpaceUserGroup(_ context.Context, _ definitionbiz.Actor, spaceID, _ string, input identitymodel.UpdateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	return s.permissionGroup(spaceID, input.DepartmentIDs), nil
}

func TestPermissionGroupDepartmentAssignmentsTransport(t *testing.T) {
	data := &organizationGroupHTTPStore{}
	server := testServer(t, data)
	const update = `{"revision":1,"name":"review","active":true,"memberIds":[]`
	const department = `,"departmentIds":["` + testOrganizationDepartmentID + `"]`
	for _, group := range []struct{ path, spaceID string }{
		{"/open/v1/tenant/permission-groups", ""},
		{"/open/v1/spaces/space-a/user-groups", "space-a"},
	} {
		for _, trial := range []struct {
			method, suffix, body string
			code                 int
			ids                  []string
		}{
			{http.MethodPost, "", `{"name":"review"` + department + "}", http.StatusCreated, []string{testOrganizationDepartmentID}},
			{http.MethodPut, "/group-a", update + department + "}", http.StatusOK, []string{testOrganizationDepartmentID}},
			{http.MethodPut, "/group-a", update + `,"departmentIds":[]}`, http.StatusOK, []string{}},
			{http.MethodPut, "/group-a", update + "}", http.StatusOK, nil},
		} {
			result := doOrganizationDirectoryRequest(server, trial.method, group.path+trial.suffix, testToken, trial.body)
			idsMatch := data.depts == nil && trial.ids == nil ||
				data.depts != nil && trial.ids != nil && slices.Equal(*data.depts, trial.ids)
			haveIDs := strings.Contains(result.Body.String(), `"departmentIds"`)
			if result.Code != trial.code || data.spaceID != group.spaceID || !idsMatch || haveIDs != (len(trial.ids) > 0) {
				t.Fatalf("%s %s: HTTP %d %s, forwarded %q %+v", trial.method, group.path, result.Code, result.Body, data.spaceID, data.depts)
			}
		}
		calls := data.calls
		for _, invalid := range []string{
			`,"departmentIds":null`, `,"departmentIds":["wrong"]`,
			`,"departmentIds":["` + strings.ToUpper(testOrganizationDepartmentID) + `"]`,
			`,"departmentIds":["` + testOrganizationDepartmentID + `","` + testOrganizationDepartmentID + `"]`,
			department + `,"DepartmentIds":[]`, `,"unknownDepartmentIds":[]`,
		} {
			result := doOrganizationDirectoryRequest(server, http.MethodPut, group.path+"/group-a", testToken, update+invalid+"}")
			if result.Code != http.StatusBadRequest || data.calls != calls {
				t.Fatalf("%s accepted %s: HTTP %d %s", group.path, invalid, result.Code, result.Body)
			}
		}
	}
}
