package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
)

type spaceUserGroupHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor   definitionbiz.Actor
	spaceID string
	groupID string
	input   identitymodel.UpdateTenantPermissionGroupInput
}

func (s *spaceUserGroupHTTPStore) UpdateSpaceUserGroup(_ context.Context, actor definitionbiz.Actor, spaceID, groupID string,
	input identitymodel.UpdateTenantPermissionGroupInput) (identitymodel.TenantPermissionGroup, error) {
	s.actor, s.spaceID, s.groupID, s.input = actor, spaceID, groupID, input
	return identitymodel.TenantPermissionGroup{
		TenantPermissionGroupSummary: identitymodel.TenantPermissionGroupSummary{
			ID: groupID, SpaceID: spaceID, Name: input.Name, Active: input.Active, Revision: input.Revision + 1,
		},
		MemberIDs: input.MemberIDs,
	}, nil
}

func TestSpaceUserGroupTransport(t *testing.T) {
	const root = "/open/v1/spaces/space-a/user-groups"
	const update = `{"name":"审核组","active":false,"memberIds":[],"revision":2}`
	data := &spaceUserGroupHTTPStore{}
	server := testServer(t, data)
	request := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, root}, {http.MethodPost, root},
		{http.MethodGet, root + "/group-a"}, {http.MethodPut, root + "/group-a"},
	} {
		result := request(target.method, target.path, oauthTestAccessToken, "")
		if result.Code != http.StatusForbidden || !strings.Contains(result.Body.String(), "application_operation_forbidden") {
			t.Fatalf("%s %s accepted an application: %d %s", target.method, target.path, result.Code, result.Body)
		}
	}
	for _, input := range []string{
		`{"name":"审核组","memberIds":[],"revision":2}`,
		`{"name":"审核组","active":false,"revision":2}`,
		strings.Replace(update, `"active":false`, `"active":null`, 1),
		strings.Replace(update, `"active":false`, `"active":false,"active":true`, 1),
	} {
		result := request(http.MethodPut, root+"/group-a", testToken, input)
		if result.Code != http.StatusBadRequest || data.spaceID != "" {
			t.Fatalf("unexpected result for invalid update %s: %d %s", input, result.Code, result.Body)
		}
	}
	result := request(http.MethodPut, root+"/group-a", testToken, update)
	if result.Code != http.StatusOK || data.spaceID != "space-a" || data.groupID != "group-a" ||
		data.actor.MemberID() != "member" || data.input.Revision != 2 || data.input.Active || data.input.MemberIDs == nil ||
		!strings.Contains(result.Body.String(), `"spaceId":"space-a"`) {
		t.Fatalf("lost the scope or update intent: %+v %d %s", data, result.Code, result.Body)
	}
}
