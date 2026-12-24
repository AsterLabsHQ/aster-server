package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

type projectSettingsHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	projectID string
	input     definitionbiz.UpdateProjectSettingsInput
}

func (s *projectSettingsHTTPStore) ProjectSettings(_ context.Context, _ definitionbiz.Actor, projectID string) (definitionbiz.ProjectSettings, error) {
	s.projectID = projectID
	return definitionbiz.ProjectSettings{ProjectID: projectID, Name: "旧名称"}, nil
}

func (s *projectSettingsHTTPStore) UpdateProjectSettings(_ context.Context, _ definitionbiz.Actor, projectID string,
	input definitionbiz.UpdateProjectSettingsInput,
) (definitionbiz.ProjectSettings, error) {
	s.projectID, s.input = projectID, input
	return definitionbiz.ProjectSettings{ProjectID: projectID, Name: input.Name}, nil
}

func TestProjectSettingsRouteContract(t *testing.T) {
	data := &projectSettingsHTTPStore{}
	server := testServer(t, data)
	request := func(method, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/open/v1/projects/project-a/settings", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	if res := request(http.MethodGet, oauthTestAccessToken, ""); res.Code != http.StatusForbidden || data.projectID != "" {
		t.Fatalf("application read %d: %s", res.Code, res.Body)
	}
	for _, body := range []string{
		`{"name":"新名称"}`,
		`{"name":"新名称","expectedName":null}`,
		`{"name":"新名称","expectedName":"旧名称","spaceId":"other"}`,
		`{"name":"新名称","name":"x","expectedName":"旧名称"}`,
	} {
		if res := request(http.MethodPut, testToken, body); res.Code != http.StatusBadRequest || data.projectID != "" {
			t.Errorf("%s returned %d: %s", body, res.Code, res.Body)
		}
	}
	if res := request(http.MethodGet, testToken, ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"name":"旧名称"`) || data.projectID != "project-a" {
		t.Fatalf("read %d: %s", res.Code, res.Body)
	}
	res := request(http.MethodPut, testToken, `{"name":"新名称","expectedName":"旧名称"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"name":"新名称"`) ||
		data.input != (definitionbiz.UpdateProjectSettingsInput{Name: "新名称", ExpectedName: "旧名称"}) {
		t.Fatalf("update %d: %s, input %+v", res.Code, res.Body, data.input)
	}
}
