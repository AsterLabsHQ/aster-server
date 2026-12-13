package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type projectDefinitionSimulationHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor     definitionbiz.Actor
	projectID string
	input     definitionbiz.ProjectDefinitionSimulationInput
}

func (s *projectDefinitionSimulationHTTPStore) SimulateProjectDefinitionDraft(_ context.Context, actor definitionbiz.Actor, projectID string,
	input definitionbiz.ProjectDefinitionSimulationInput) (definitionbiz.ProjectDefinitionSimulationResult, error) {
	s.actor, s.projectID, s.input = actor, projectID, input
	if input.BaseProjectRevision == 3 {
		return configmodel.ProjectDefinitionSimulationResult{}, &errs.Error{Status: http.StatusConflict, Code: "stale_config_revision", Message: "the project configuration changed"}
	}
	if input.DraftRevision == 1 {
		return configmodel.ProjectDefinitionSimulationResult{}, &errs.Error{Status: http.StatusConflict, Code: "stale_project_definition_draft", Message: "the project definition draft changed"}
	}
	return configmodel.ProjectDefinitionSimulationResult{
		TemplateSimulationResult: configmodel.TemplateSimulationResult{DraftRevision: input.DraftRevision, TypeID: input.TypeID, TaskTemplateID: "draft-tasks", Mode: "status"},
		ProjectID:                projectID,
		BaseProjectRevision:      input.BaseProjectRevision,
		RoleDefaultsRevision:     0,
		RestoredFromRevision:     2,
	}, nil
}

func TestProjectDefinitionSimulationRoute(t *testing.T) {
	const path = "/open/v1/projects/allowed/definition-draft:simulate"
	const required = `"draftRevision":2,"typeId":"issue","baseProjectRevision":4`
	const samples = `"roleDefaultBindings":{"project-review":["sample-a"],"project-clear":[]},"nodeAssigneeBindings":{"node-only":[]}`
	for _, tc := range []struct {
		name, body, token, contains string
		status                      int
		reachesStore                bool
	}{
		{name: "missing base", body: `{"draftRevision":2,"typeId":"issue"}`, token: testToken, status: 400, contains: `"invalid_revision"`},
		{name: "zero base", body: `{"draftRevision":2,"typeId":"issue","baseProjectRevision":0}`, token: testToken, status: 400, contains: `"invalid_revision"`},
		{name: "stale base", body: `{"draftRevision":2,"typeId":"issue","baseProjectRevision":3}`, token: testToken, status: 409, contains: `"stale_config_revision"`, reachesStore: true},
		{name: "stale draft", body: `{"draftRevision":1,"typeId":"issue","baseProjectRevision":4}`, token: testToken, status: 409, contains: `"stale_project_definition_draft"`, reachesStore: true},
		{name: "null members", body: `{` + required + `,"roleDefaultBindings":{"routing":null}}`, token: testToken, status: 400, contains: `"invalid_json"`},
		{name: "invalid member", body: `{` + required + `,"roleDefaultBindings":{"routing":["a/b"]}}`, token: testToken, status: 400, contains: `"invalid_json"`},
		{name: "duplicate member", body: `{` + required + `,"roleDefaultBindings":{"routing":["one","one"]}}`, token: testToken, status: 400, contains: `"invalid_json"`},
		{name: "duplicate binding", body: `{` + required + `,"roleDefaultBindings":{"routing":[],"routing":["sample"]}}`, token: testToken, status: 400, contains: `"invalid_json"`},
		{name: "invalid shared step", body: `{` + required + `,"steps":[{"Action":"transition","actorId":"sample"}]}`, token: testToken, status: 400, contains: `"invalid_json"`},
		{name: "application forbidden", body: `{` + required + `}`, token: oauthTestAccessToken, status: 403, contains: `"application_operation_forbidden"`},
		{name: "project simulation", body: `{` + required + `,` + samples + `,"steps":[{"action":"transition","actorId":"sample-a","targetStatusId":"resolved"}]}`, token: testToken, status: 200, contains: `"roleDefaultsRevision":0`, reachesStore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectDefinitionSimulationHTTPStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+tc.token)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("definition simulation got %d: %s", response.Code, response.Body)
			}
			if !tc.reachesStore {
				if data.projectID != "" {
					t.Fatal("rejected simulation reached the store")
				}
				return
			}
			if data.projectID != "allowed" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID != response.Header().Get("X-Request-ID") {
				t.Fatalf("unexpected store scope: project %s, actor %+v", data.projectID, data.actor)
			}
			if tc.status == 200 {
				if !strings.Contains(response.Body.String(), `"restoredFromRevision":2`) || !strings.Contains(response.Body.String(), `"draftRevision":2`) ||
					!strings.Contains(response.Body.String(), `"taskTemplateId":"draft-tasks"`) {
					t.Fatalf("lost simulation provenance or template selection: %s", response.Body)
				}
				if data.input.BaseProjectRevision != 4 || data.input.TypeID != "issue" || len(data.input.Steps) != 1 || data.input.Steps[0].TargetStatusID != "resolved" ||
					!slices.Equal(data.input.RoleDefaultBindings["project-review"], []string{"sample-a"}) || data.input.RoleDefaultBindings["project-clear"] == nil ||
					data.input.NodeAssigneeBindings["node-only"] == nil {
					t.Fatalf("simulation lost shared inputs or explicit empty overrides: %+v", data.input)
				}
			}
		})
	}
}
