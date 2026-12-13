package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
)

type spaceDepartmentGrantsHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor    definitionbiz.Actor
	spaceID  string
	input    definitionbiz.SpaceDepartmentGrantsInput
	response definitionbiz.SpaceDepartmentGrants
	err      error
	reads    int
	writes   int
}

func (s *spaceDepartmentGrantsHTTPStore) SpaceDepartmentGrants(_ context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceDepartmentGrants, error) {
	s.actor, s.spaceID = actor, spaceID
	s.reads++
	return s.response, s.err
}

func (s *spaceDepartmentGrantsHTTPStore) ReplaceSpaceDepartmentGrants(_ context.Context, actor definitionbiz.Actor, spaceID string,
	input definitionbiz.SpaceDepartmentGrantsInput) (definitionbiz.SpaceDepartmentGrants, error) {
	s.actor, s.spaceID, s.input = actor, spaceID, input
	s.writes++
	if s.err != nil {
		return definitionbiz.SpaceDepartmentGrants{}, s.err
	}
	s.response = definitionbiz.SpaceDepartmentGrants{Revision: input.Revision + 1, AdminDepartmentIDs: input.AdminDepartmentIDs, MemberDepartmentIDs: input.MemberDepartmentIDs}
	return s.response, nil
}

func (s *spaceDepartmentGrantsHTTPStore) SpaceUserGroups(_ context.Context, _ definitionbiz.Actor, _ string) (definitionbiz.SpaceUserGroupDirectory, error) {
	return definitionbiz.SpaceUserGroupDirectory{
		DepartmentGrantRevision: s.response.Revision,
		SystemGroups: []definitionbiz.SpaceSystemUserGroup{
			{ID: "admin", Name: "管理员", MemberIDs: []string{"member"}, DepartmentIDs: s.response.AdminDepartmentIDs},
			{ID: "member", Name: "成员", MemberIDs: []string{"member"}, DepartmentIDs: s.response.MemberDepartmentIDs},
		},
		CustomGroups: []identitymodel.TenantPermissionGroupSummary{},
	}, nil
}

func TestSpaceDepartmentGrantsTransport(t *testing.T) {
	const spacePath = "/open/v1/spaces/space-a"
	const grantPath = spacePath + "/system-user-group-departments"
	const department = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
	const empty = `{"revision":0,"adminDepartmentIds":[],"memberDepartmentIds":[]}`
	data := &spaceDepartmentGrantsHTTPStore{response: definitionbiz.SpaceDepartmentGrants{AdminDepartmentIDs: []string{}, MemberDepartmentIDs: []string{}}}
	server := testServer(t, data)
	request := func(method, path, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s omitted no-store: %d %s", method, path, res.Code, res.Body)
		}
		return res
	}
	assertError := func(res *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if res.Code != status || !strings.Contains(res.Body.String(), `"`+code+`"`) {
			t.Fatalf("expected %d %s, got %d %s", status, code, res.Code, res.Body)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		assertError(request(method, grantPath, "", empty), http.StatusUnauthorized, "unauthenticated")
		assertError(request(method, grantPath, oauthTestAccessToken, empty), http.StatusForbidden, "application_operation_forbidden")
	}
	assertError(request(http.MethodGet, "/open/v1/spaces/invalid!/system-user-group-departments", testToken, ""), http.StatusBadRequest, "invalid_path")
	if data.reads != 0 || data.writes != 0 {
		t.Fatalf("unauthorized or invalid space requests reached the store: %+v", data)
	}
	result := request(http.MethodGet, grantPath, testToken, "")
	if result.Code != http.StatusOK || strings.TrimSpace(result.Body.String()) != empty || data.spaceID != "space-a" || data.actor.MemberID() != "member" {
		t.Fatalf("initial grants did not preserve explicit empty arrays, revision zero and scope: %+v %d %s", data, result.Code, result.Body)
	}
	data.err = &errs.Error{Status: http.StatusForbidden, Code: "space_admin_required", Message: "需要空间管理员权限"}
	assertError(request(http.MethodGet, grantPath, testToken, ""), http.StatusForbidden, "space_admin_required")
	assertError(request(http.MethodPut, grantPath, testToken, empty), http.StatusForbidden, "space_admin_required")
	data.err = nil
	writesBefore := data.writes

	for _, body := range []string{
		`null`, `[]`, `{"adminDepartmentIds":[],"memberDepartmentIds":[]}`,
		`{"revision":0,"adminDepartmentIds":[]}`, `{"revision":0,"memberDepartmentIds":[]}`,
		strings.Replace(empty, `"revision":0`, `"revision":null`, 1),
		strings.Replace(empty, `"revision":0`, `"revision":0,"revision":1`, 1),
		strings.Replace(empty, `"revision":0`, `"Revision":0`, 1),
		strings.Replace(empty, `"revision":0`, `"revision":0,"unknown":true`, 1),
		strings.Replace(empty, `"adminDepartmentIds":[]`, `"adminDepartmentIds":null`, 1),
		strings.Replace(empty, `"memberDepartmentIds":[]`, `"memberDepartmentIds":null`, 1),
		strings.Replace(empty, `"memberDepartmentIds":[]`, `"memberDepartmentIds":{}`, 1),
	} {
		assertError(request(http.MethodPut, grantPath, testToken, body), http.StatusBadRequest, "invalid_json")
	}
	for _, body := range []string{
		strings.Replace(empty, `"revision":0`, `"revision":-1`, 1),
		strings.Replace(empty, `"adminDepartmentIds":[]`, `"adminDepartmentIds":[null]`, 1),
		strings.Replace(empty, `"adminDepartmentIds":[]`, `"adminDepartmentIds":["not-a-uuid"]`, 1),
		strings.Replace(empty, `"memberDepartmentIds":[]`, `"memberDepartmentIds":["`+strings.ToUpper(department)+`"]`, 1),
		strings.Replace(empty, `"memberDepartmentIds":[]`, `"memberDepartmentIds":["`+department+`","`+department+`"]`, 1),
	} {
		assertError(request(http.MethodPut, grantPath, testToken, body), http.StatusBadRequest, "invalid_space_department_grants")
	}
	many := make([]string, 1001)
	for i := range many {
		many[i] = fmt.Sprintf("00000000-0000-7000-8000-%012x", i)
	}
	tooMany, err := json.Marshal(definitionbiz.SpaceDepartmentGrantsInput{AdminDepartmentIDs: many, MemberDepartmentIDs: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	assertError(request(http.MethodPut, grantPath, testToken, string(tooMany)), http.StatusBadRequest, "invalid_space_department_grants")
	if data.writes != writesBefore {
		t.Fatalf("invalid grant changes reached the store: %+v", data.input)
	}
	const overlap = `{"revision":0,"adminDepartmentIds":["` + department + `"],"memberDepartmentIds":["` + department + `"]}`
	result = request(http.MethodPut, grantPath, testToken, overlap)
	if result.Code != http.StatusOK || data.input.Revision != 0 || data.spaceID != "space-a" || data.actor.MemberID() != "member" ||
		!slices.Equal(data.input.AdminDepartmentIDs, []string{department}) || !slices.Equal(data.input.MemberDepartmentIDs, []string{department}) ||
		strings.TrimSpace(result.Body.String()) != strings.Replace(overlap, `"revision":0`, `"revision":1`, 1) {
		t.Fatalf("valid department overlap did not reach the scoped store or response: %+v %d %s", data, result.Code, result.Body)
	}
	listed := request(http.MethodGet, spacePath+"/user-groups", testToken, "")
	var directory definitionbiz.SpaceUserGroupDirectory
	if err := json.Unmarshal(listed.Body.Bytes(), &directory); err != nil {
		t.Fatal(err)
	}
	if listed.Code != http.StatusOK || directory.DepartmentGrantRevision != 1 || len(directory.SystemGroups) != 2 ||
		!slices.Equal(directory.SystemGroups[0].DepartmentIDs, []string{department}) || !slices.Equal(directory.SystemGroups[1].DepartmentIDs, []string{department}) {
		t.Fatalf("existing system roster endpoint omitted configured departments or revision: %d %s", listed.Code, listed.Body)
	}
	data.err = &errs.Error{Status: http.StatusConflict, Code: "stale_space_department_grant_revision", Message: "部门授权已更新"}
	assertError(request(http.MethodPut, grantPath, testToken, empty), http.StatusConflict, "stale_space_department_grant_revision")
	data.err = nil
	result = request(http.MethodPut, grantPath, testToken, strings.Replace(empty, `"revision":0`, `"revision":1`, 1))
	if result.Code != http.StatusOK || data.input.AdminDepartmentIDs == nil || data.input.MemberDepartmentIDs == nil ||
		strings.TrimSpace(result.Body.String()) != strings.Replace(empty, `"revision":0`, `"revision":2`, 1) {
		t.Fatalf("explicit empty lists did not clear department grants: %+v %d %s", data.input, result.Code, result.Body)
	}
	atLimit, err := json.Marshal(definitionbiz.SpaceDepartmentGrantsInput{Revision: 2, AdminDepartmentIDs: many[:1000], MemberDepartmentIDs: many[:1000]})
	if err != nil {
		t.Fatal(err)
	}
	result = request(http.MethodPut, grantPath, testToken, string(atLimit))
	if result.Code != http.StatusOK || data.response.Revision != 3 || len(data.input.AdminDepartmentIDs) != 1000 || len(data.input.MemberDepartmentIDs) != 1000 {
		t.Fatalf("maximum size request was rejected: status=%d admin=%d member=%d", result.Code, len(data.input.AdminDepartmentIDs), len(data.input.MemberDepartmentIDs))
	}
}
