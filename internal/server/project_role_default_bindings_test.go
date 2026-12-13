package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

type projectRoleDefaultsHTTPStore struct {
	workitembiz.Repo
	project string
	input   workitembiz.ReplaceProjectRoleDefaultBindingsInput
}

func (s *projectRoleDefaultsHTTPStore) ReplaceProjectRoleDefaultBindings(_ context.Context, _ workitembiz.Actor, project string, input workitembiz.ReplaceProjectRoleDefaultBindingsInput) (workitembiz.ProjectRoleDefaultBindings, error) {
	s.project, s.input = project, input
	return workitembiz.ProjectRoleDefaultBindings{Revision: 1, ConfigRevision: 2, Keys: []string{"review"}, Bindings: input.Bindings, Candidates: []workitemdata.Member{}}, nil
}

func TestReplaceProjectRoleDefaultBindingsRequest(t *testing.T) {
	data := &projectRoleDefaultsHTTPStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project-a/role-default-bindings"
	cases := []struct {
		body string
		code string
	}{
		{`{"bindings":[]}`, "invalid_role_default_bindings"},
		{`{"expectedRevision":-1,"bindings":[]}`, "invalid_role_default_bindings"},
		{`{"expectedRevision":0,"expectedConfigRevision":0,"bindings":[]}`, "invalid_revision"},
		{`{"expectedRevision":0}`, "invalid_role_default_bindings"},
		{`{"expectedRevision":0,"bindings":[{"key":"review"}]}`, "invalid_role_default_bindings"},
		{`{"expectedRevision":0,"bindings":[{"key":"review","memberIds":["invalid id"]}]}`, "invalid_role_default_bindings"},
		{`{"expectedRevision":0,"bindings":[{"key":"review","memberIds":null}]}`, "invalid_json"},
		{`{"expectedRevision":0,"bindings":[{"key":"review","memberIds":[],"memberIds":[]}]}`, "invalid_json"},
	}
	put := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	for _, tc := range cases {
		response := put(tc.body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("PUT %s returned %d: %s", tc.body, response.Code, response.Body)
		}
	}
	if data.project != "" {
		t.Fatal("invalid requests reached storage")
	}
	response := put(`{"expectedRevision":0,"expectedConfigRevision":2,"bindings":[{"key":"review","memberIds":["member-a"]}]}`)
	if response.Code != http.StatusOK || data.project != "project-a" || data.input.ExpectedRevision != 0 ||
		data.input.ExpectedConfigRevision == nil || *data.input.ExpectedConfigRevision != 2 || len(data.input.Bindings) != 1 {
		t.Fatalf("valid request returned %d: %s; storage received %+v", response.Code, response.Body, data.input)
	}
}
