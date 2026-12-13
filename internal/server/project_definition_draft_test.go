package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type projectDefinitionDraftHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	projectID string
	actor     definitionbiz.Actor
	save      configmodel.SaveProjectDefinitionDraftInput
	preview   configmodel.PreviewProjectDefinitionDraftInput
	publish   configmodel.PublishProjectDefinitionDraftInput
	reads     int
	saves     int
	previews  int
	publishes int
}

const projectDefinitionPreviewTestHash = "a16e66e215d2976197aa1f3056c68e5cb1c5d9857d9d7c99789007bf7c9e9fed"

func (s *projectDefinitionDraftHTTPStore) ProjectDefinitionDraft(_ context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectDefinitionDraft, error) {
	s.projectID, s.actor = projectID, actor
	s.reads++
	return definitionbiz.ProjectDefinitionDraft{ProjectID: projectID, Revision: 0, BaseProjectRevision: 4}, nil
}

func (s *projectDefinitionDraftHTTPStore) SaveProjectDefinitionDraft(_ context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.SaveProjectDefinitionDraftInput) (definitionbiz.ProjectDefinitionDraft, error) {
	s.projectID, s.actor, s.save = projectID, actor, input
	s.saves++
	return definitionbiz.ProjectDefinitionDraft{ProjectID: projectID, Revision: input.Revision + 1, BaseProjectRevision: input.BaseProjectRevision, Configuration: input.Configuration}, nil
}

func (s *projectDefinitionDraftHTTPStore) PreviewProjectDefinitionDraft(_ context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.PreviewProjectDefinitionDraftInput) (definitionbiz.ProjectDefinitionPublishPreview, error) {
	s.projectID, s.actor, s.preview = projectID, actor, input
	s.previews++
	if input.BaseProjectRevision != 4 {
		return definitionbiz.ProjectDefinitionPublishPreview{}, &errs.Error{Status: http.StatusConflict, Code: "stale_config_revision", Message: "the project configuration changed"}
	}
	preview := definitionbiz.ProjectDefinitionPublishPreview{
		ProjectID: projectID, DraftRevision: input.Revision, BaseProjectRevision: input.BaseProjectRevision,
		Changes: []configmodel.ProjectDefinitionPublishChange{
			{Kind: "field", ID: "priority", Name: "优先级", Action: "updated"},
		},
		AffectedTypes: []configmodel.ProjectDefinitionPublishTypeImpact{
			{TypeID: "requirement", ActiveRecordCount: 2, ArchivedRecordCount: 1},
		},
		Issues: []configmodel.ProjectDefinitionPublishIssue{},
	}
	if input.Revision == 2 {
		preview.Issues = append(preview.Issues, configmodel.ProjectDefinitionPublishIssue{
			Code: "invalid_field", Message: "修正字段后发布",
			Location: &configmodel.TemplatePublicationLocation{Section: "fields", ID: "priority", Name: "优先级"},
		})
		return preview, nil
	}
	preview.CanPublish, preview.PreviewHash = true, projectDefinitionPreviewTestHash
	return preview, nil
}

func (s *projectDefinitionDraftHTTPStore) PublishProjectDefinitionDraft(_ context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.PublishProjectDefinitionDraftInput) (definitionbiz.ProjectConfig, error) {
	s.projectID, s.actor, s.publish = projectID, actor, input
	s.publishes++
	if input.Revision != 1 {
		return definitionbiz.ProjectConfig{}, &errs.Error{Status: http.StatusConflict, Code: "stale_project_definition_draft", Message: "the project definition draft changed"}
	}
	if input.PreviewHash != "" && input.PreviewHash != projectDefinitionPreviewTestHash {
		return definitionbiz.ProjectConfig{}, &errs.Error{Status: http.StatusConflict, Code: "stale_project_definition_preview", Message: "the project definition preview changed"}
	}
	return definitionbiz.ProjectConfig{Revision: input.BaseProjectRevision + 1}, nil
}

func TestProjectDefinitionDraftRoutes(t *testing.T) {
	const draftPath = "/open/v1/projects/allowed/definition-draft"
	const publishPath = draftPath + ":publish"
	const config = `{"types":[],"fields":[],"roles":[],"relations":[],"workflows":[],"forms":[]}`
	for _, tc := range []struct {
		name, method, path, token, body, contains string
		status                                    int
		reads, saves, publishes                   int
	}{
		{name: "missing credentials", method: http.MethodGet, path: draftPath, status: 401, contains: `"unauthenticated"`},
		{name: "application read", method: http.MethodGet, path: draftPath, token: oauthTestAccessToken, status: 403, contains: `"application_operation_forbidden"`},
		{name: "application save", method: http.MethodPut, path: draftPath, token: oauthTestAccessToken, status: 403, contains: `"application_operation_forbidden"`},
		{name: "application publish", method: http.MethodPost, path: publishPath, token: oauthTestAccessToken, status: 403, contains: `"application_operation_forbidden"`},
		{name: "read", method: http.MethodGet, path: draftPath, token: testToken, status: 200, contains: `"baseProjectRevision":4`, reads: 1},
		{name: "omitted revision", method: http.MethodPut, path: draftPath, token: testToken, body: `{"baseProjectRevision":4,"configuration":` + config + `}`, status: 400, contains: `"invalid_revision"`},
		{name: "omitted collection", method: http.MethodPut, path: draftPath, token: testToken, body: `{"revision":0,"baseProjectRevision":4,"configuration":{}}`, status: 400, contains: `"invalid_project_definition"`},
		{name: "nested duplicate", method: http.MethodPut, path: draftPath, token: testToken, body: `{"revision":0,"baseProjectRevision":4,"configuration":{"fields":[],"Fields":[]}}`, status: 400, contains: `"invalid_json"`},
		{name: "first save", method: http.MethodPut, path: draftPath, token: testToken, body: `{"revision":0,"baseProjectRevision":4,"configuration":` + config + `}`, status: 200, contains: `"revision":1`, saves: 1},
		{name: "publish without draft", method: http.MethodPost, path: publishPath, token: testToken, body: `{"revision":0,"baseProjectRevision":4}`, status: 400, contains: `"invalid_revision"`},
		{name: "stale publish", method: http.MethodPost, path: publishPath, token: testToken, body: `{"revision":2,"baseProjectRevision":4}`, status: 409, contains: `"stale_project_definition_draft"`, publishes: 1},
		{name: "publish", method: http.MethodPost, path: publishPath, token: testToken, body: `{"revision":1,"baseProjectRevision":4}`, status: 200, contains: `"revision":5`, publishes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectDefinitionDraftHTTPStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.method != http.MethodGet {
				request.Header.Set("Content-Type", "application/json")
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("draft operation got %d: %s", response.Code, response.Body)
			}
			if data.reads != tc.reads || data.saves != tc.saves || data.publishes != tc.publishes {
				t.Fatalf("unexpected store calls: %d reads, %d saves, %d publishes", data.reads, data.saves, data.publishes)
			}
			if tc.reads+tc.saves+tc.publishes != 0 && (data.projectID != "allowed" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID != response.Header().Get("X-Request-ID")) {
				t.Fatalf("unexpected store scope: project %s, actor %+v", data.projectID, data.actor)
			}
			if tc.saves != 0 && (data.save.Revision != 0 || data.save.BaseProjectRevision != 4 || data.save.Configuration.Workflows == nil) {
				t.Fatalf("definition save lost input: %+v", data.save)
			}
			if tc.publishes != 0 && data.publish.BaseProjectRevision != 4 {
				t.Fatalf("definition publish lost its base revision: %+v", data.publish)
			}
		})
	}
}

func TestProjectDefinitionDraftManagerVisibilityTransport(t *testing.T) {
	const path = "/open/v1/projects/allowed/definition-draft"
	const valid = `[{"source":"creator","scope":"direct"},{"source":"role","roleId":"reviewer","scope":"chain"}]`
	data := &projectDefinitionDraftHTTPStore{}
	server := testServer(t, data)
	save := func(selectors string) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"revision":0,"baseProjectRevision":4,"configuration":{"types":[{"id":"issue","key":"issue","name":"Issue","roleIds":["reviewer"],"visibilityRules":[{"id":"manager-audience","name":"Manager audience","match":"always","conditions":[],"managersOf":` + selectors + `}]}],"fields":[],"roles":[{"id":"reviewer","key":"reviewer","name":"Reviewer"}],"relations":[],"workflows":[],"forms":[]}}`
		request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+testToken)
		request.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		server.ServeHTTP(result, request)
		return result
	}
	for _, invalid := range []string{
		`null`,
		`[{"source":"creator","scope":"direct","Scope":"chain"}]`,
		`[{"source":"creator","scope":"direct","managerId":"other"}]`,
	} {
		result := save(invalid)
		if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), `"invalid_json"`) {
			t.Fatalf("manager selector %s returned HTTP %d %s", invalid, result.Code, result.Body)
		}
	}
	if data.saves != 0 {
		t.Fatal("malformed manager selectors reached storage")
	}
	result := save(valid)
	if result.Code != http.StatusOK || data.saves != 1 || !strings.Contains(result.Body.String(), `"managersOf"`) {
		t.Fatalf("valid manager selectors failed draft round trip: HTTP %d %s", result.Code, result.Body)
	}
	selectors := data.save.Configuration.Types[0].VisibilityRules[0].ManagersOf
	if len(selectors) != 2 || selectors[0].Source != "creator" || selectors[0].Scope != "direct" ||
		selectors[1].Source != "role" || selectors[1].RoleID != "reviewer" || selectors[1].Scope != "chain" {
		t.Fatalf("manager selector scope or role was lost in the request: %+v", selectors)
	}
}

func TestProjectDefinitionDraftPreviewRoutes(t *testing.T) {
	const path = "/open/v1/projects/allowed/definition-draft:"
	const revisions = `"revision":1,"baseProjectRevision":4`
	for _, tc := range []struct {
		name, operation, token, body, contains string
		status                                 int
		previews, publishes                    int
		expectedHash                           string
		expectedPreviewRevision                int64
	}{
		{name: "preview", operation: "preview", token: testToken, body: `{` + revisions + `}`, status: 200, contains: `"previewHash":"` + projectDefinitionPreviewTestHash + `"`, previews: 1, expectedPreviewRevision: 1},
		{name: "blocked preview with location", operation: "preview", token: testToken, body: `{"revision":2,"baseProjectRevision":4}`, status: 200, contains: `"location":{"section":"fields","id":"priority"`, previews: 1, expectedPreviewRevision: 2},
		{name: "application preview", operation: "preview", token: oauthTestAccessToken, body: `{` + revisions + `}`, status: 403, contains: `"application_operation_forbidden"`},
		{name: "zero revision", operation: "preview", token: testToken, body: `{"revision":0,"baseProjectRevision":4}`, status: 400, contains: `"invalid_revision"`},
		{name: "stale base", operation: "preview", token: testToken, body: `{"revision":1,"baseProjectRevision":3}`, status: 409, contains: `"stale_config_revision"`, previews: 1, expectedPreviewRevision: 1},
		{name: "preview rejects confirmation", operation: "preview", token: testToken, body: `{` + revisions + `,"previewHash":"` + projectDefinitionPreviewTestHash + `"}`, status: 400, contains: `"invalid_json"`},
		{name: "publish with confirmation", operation: "publish", token: testToken, body: `{` + revisions + `,"previewHash":"` + projectDefinitionPreviewTestHash + `"}`, status: 200, contains: `"revision":5`, publishes: 1, expectedHash: projectDefinitionPreviewTestHash},
		{name: "malformed confirmation", operation: "publish", token: testToken, body: `{` + revisions + `,"previewHash":""}`, status: 400, contains: `"invalid_json"`},
		{name: "stale confirmation", operation: "publish", token: testToken, body: `{` + revisions + `,"previewHash":"` + strings.Repeat("b", 64) + `"}`, status: 409, contains: `"stale_project_definition_preview"`, publishes: 1, expectedHash: strings.Repeat("b", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectDefinitionDraftHTTPStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(http.MethodPost, path+tc.operation, strings.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+tc.token)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("definition %s got %d: %s", tc.operation, response.Code, response.Body)
			}
			if data.previews != tc.previews || data.publishes != tc.publishes || data.publish.PreviewHash != tc.expectedHash {
				t.Fatalf("unexpected call results: %d previews, %d publishes, hash %q", data.previews, data.publishes, data.publish.PreviewHash)
			}
			if tc.previews+tc.publishes != 0 && (data.projectID != "allowed" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID != response.Header().Get("X-Request-ID")) {
				t.Fatalf("unexpected store scope: project %s, actor %+v", data.projectID, data.actor)
			}
			if tc.previews != 0 && (data.preview.Revision != tc.expectedPreviewRevision || (tc.status == 200 && data.preview.BaseProjectRevision != 4)) {
				t.Fatalf("definition preview lost revisions: %+v", data.preview)
			}
			if tc.expectedPreviewRevision == 2 && (!strings.Contains(response.Body.String(), `"canPublish":false`) || strings.Contains(response.Body.String(), `"previewHash"`)) {
				t.Fatalf("blocked preview exposed confirmation: %s", response.Body)
			}
		})
	}
}
