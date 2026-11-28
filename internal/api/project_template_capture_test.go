package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

const templateCaptureTestHash = "a16e66e215d2976197aa1f3056c68e5cb1c5d9857d9d7c99789007bf7c9e9fed"

type projectTemplateCaptureHTTPStore struct {
	applicationHTTPTestStore
	caller                 store.Principal
	operation              string
	projectID              string
	hash                   string
	independentDefinitions bool
	draftOnly              bool
}

func (s *projectTemplateCaptureHTTPStore) PreviewProjectTemplateCapture(_ context.Context, actor store.Principal, projectID string, independentDefinitions bool) (store.ProjectTemplateCapturePreview, error) {
	s.caller, s.operation, s.projectID = actor, "preview", projectID
	s.independentDefinitions = independentDefinitions
	if projectID == "member-only" {
		return store.ProjectTemplateCapturePreview{}, &store.Error{Status: 403, Code: "project_admin_required", Message: "project administrator required"}
	}
	if projectID == "home-member-only" && independentDefinitions {
		return store.ProjectTemplateCapturePreview{}, &store.Error{Status: 403, Code: "space_admin_required", Message: "space administrator required"}
	}
	preview := store.ProjectTemplateCapturePreview{ProjectID: projectID, SourceProjectConfigRevision: 8,
		PreviewHash: templateCaptureTestHash, SpaceID: "production", SpaceReleaseRevision: 4}
	if independentDefinitions {
		preview.IndependentDefinitions = true
		preview.SpaceReleaseRevision = 0
		preview.SpaceConfiguration = &store.SpaceConfiguration{Revision: 1}
	}
	return preview, nil
}

func (s *projectTemplateCaptureHTTPStore) CreateTemplate(_ context.Context, actor store.Principal, input store.CreateTemplateInput) (store.Template, error) {
	s.caller, s.operation, s.projectID, s.hash = actor, "create", input.ProjectID, input.CapturePreviewHash
	s.independentDefinitions, s.draftOnly = input.IndependentDefinitions, input.DraftOnly
	return store.Template{ID: "new-template", Name: input.Name, IndependentDefinitions: input.IndependentDefinitions},
		captureConfirmationFixtureError(input.ProjectID, input.CapturePreviewHash)
}

func (s *projectTemplateCaptureHTTPStore) SaveTemplateDraft(_ context.Context, actor store.Principal, _ string, input store.SaveProjectTemplateDraftInput) (store.ProjectTemplateDraft, error) {
	s.caller, s.operation, s.projectID, s.hash = actor, "save", input.ProjectID, input.CapturePreviewHash
	return store.ProjectTemplateDraft{ProjectTemplateDraftSummary: store.ProjectTemplateDraftSummary{
		ProjectID: input.ProjectID, SourceProjectConfigRevision: 8, DraftRevision: input.DraftRevision + 1,
	}}, captureConfirmationFixtureError(input.ProjectID, input.CapturePreviewHash)
}

func captureConfirmationFixtureError(projectID, hash string) error {
	if hash == "" {
		return nil
	}
	if projectID == "" {
		return &store.Error{Status: 400, Code: "invalid_template_capture_preview", Message: "a source project is required"}
	}
	if hash != templateCaptureTestHash {
		return &store.Error{Status: 409, Code: "stale_template_capture_preview", Message: "the project capture preview changed"}
	}
	return nil
}

func TestProjectTemplateCapturePreviewRoute(t *testing.T) {
	const projects = "/open/v1/projects/"
	for _, tc := range []struct {
		name, token, projectID, query, contains string
		status                                  int
		called, independentDefinitions          bool
	}{
		{name: "requires credentials", projectID: "source", status: 401, contains: `"unauthenticated"`},
		{name: "application forbidden", projectID: "source", token: oauthTestAccessToken, status: 403, contains: `"application_operation_forbidden"`},
		{name: "member without administration", projectID: "member-only", token: testToken, status: 403, contains: `"project_admin_required"`, called: true},
		{name: "preview", projectID: "source", token: testToken, status: 200, contains: `"previewHash":"` + templateCaptureTestHash + `"`, called: true},
		{name: "explicit default", projectID: "source", token: testToken, query: "?independentDefinitions=false", status: 200, contains: `"independentDefinitions":false`, called: true},
		{name: "independent", projectID: "source", token: testToken, query: "?independentDefinitions=true", status: 200, contains: `"independentDefinitions":true`, called: true, independentDefinitions: true},
		{name: "independent requires home administrator", projectID: "home-member-only", token: testToken, query: "?independentDefinitions=true", status: 403, contains: `"space_admin_required"`, called: true, independentDefinitions: true},
		{name: "empty mode", projectID: "source", token: testToken, query: "?independentDefinitions", status: 400, contains: `"invalid_query"`},
		{name: "noncanonical mode", projectID: "source", token: testToken, query: "?independentDefinitions=TRUE", status: 400, contains: `"invalid_query"`},
		{name: "repeated mode", projectID: "source", token: testToken, query: "?independentDefinitions=false&independentDefinitions=false", status: 400, contains: `"invalid_query"`},
		{name: "malformed query", projectID: "source", token: testToken, query: "?independentDefinitions=%ZZ", status: 400, contains: `"invalid_query"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectTemplateCaptureHTTPStore{}
			server := testServer(t, data, false)
			request := httptest.NewRequest(http.MethodGet, projects+tc.projectID+"/template-capture-preview"+tc.query, nil)
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("capture preview returned %d: %s", response.Code, response.Body)
			}
			if (data.operation == "preview") != tc.called || (tc.called && (data.projectID != tc.projectID || data.caller.MemberID != "member" ||
				data.caller.TenantID != "tenant" || data.caller.RequestID != response.Header().Get("X-Request-ID") ||
				data.independentDefinitions != tc.independentDefinitions)) {
				t.Fatalf("capture preview used wrong request scope: %+v", data)
			}
			if tc.status == 200 && !strings.Contains(response.Body.String(), `"sourceProjectConfigRevision":8`) {
				t.Fatalf("preview response lost source revision: %s", response.Body)
			}
			if tc.status == 200 && tc.independentDefinitions && (!strings.Contains(response.Body.String(), `"spaceConfiguration":{`) ||
				strings.Contains(response.Body.String(), `"spaceReleaseRevision"`)) {
				t.Fatalf("independent preview lost its definition or still pins a shared release: %s", response.Body)
			}
		})
	}
}

func TestProjectTemplateCaptureConfirmationRoutes(t *testing.T) {
	const create, draft = "/open/v1/templates", "/open/v1/templates/template/draft"
	const confirmation = `,"capturePreviewHash":"` + templateCaptureTestHash + `"`
	const staleHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const stale = `,"capturePreviewHash":"` + staleHash + `"`
	for _, tc := range []struct {
		name, method, path, body, operation, hash, contains string
		status                                              int
		independentDefinitions, draftOnly                   bool
	}{
		{name: "legacy create", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source"}`, operation: "create", contains: `"id":"new-template"`, status: 201},
		{name: "confirmed create", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source"` + confirmation + `}`, operation: "create", hash: templateCaptureTestHash, contains: `"id":"new-template"`, status: 201},
		{name: "confirmed independent draft capture", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","independentDefinitions":true,"draftOnly":true` + confirmation + `}`, operation: "create", hash: templateCaptureTestHash, contains: `"independentDefinitions":true`, status: 201, independentDefinitions: true, draftOnly: true},
		{name: "independent capture requires draft", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","independentDefinitions":true}`, contains: `"invalid_template_source"`, status: 400},
		{name: "independent capture inherits home space", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","spaceId":"override","independentDefinitions":true,"draftOnly":true}`, contains: `"invalid_template_source"`, status: 400},
		{name: "stale create", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source"` + stale + `}`, operation: "create", hash: staleHash, contains: `"stale_template_capture_preview"`, status: 409},
		{name: "unpaired create", method: http.MethodPost, path: create, body: `{"name":"Template","spaceId":"production","spaceReleaseRevision":2` + confirmation + `}`, operation: "create", hash: templateCaptureTestHash, contains: `"invalid_template_capture_preview"`, status: 400},
		{name: "malformed create hash", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","capturePreviewHash":""}`, contains: `"invalid_json"`, status: 400},
		{name: "legacy draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source"}`, operation: "save", contains: `"sourceProjectConfigRevision":8`, status: 200},
		{name: "confirmed draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source"` + confirmation + `}`, operation: "save", hash: templateCaptureTestHash, contains: `"sourceProjectConfigRevision":8`, status: 200},
		{name: "stale draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source"` + stale + `}`, operation: "save", hash: staleHash, contains: `"stale_template_capture_preview"`, status: 409},
		{name: "unpaired draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1` + confirmation + `}`, operation: "save", hash: templateCaptureTestHash, contains: `"invalid_template_capture_preview"`, status: 400},
		{name: "uppercase draft hash", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source","capturePreviewHash":"` + strings.ToUpper(templateCaptureTestHash) + `"}`, contains: `"invalid_json"`, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectTemplateCaptureHTTPStore{}
			server := testServer(t, data, false)
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+testToken)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) || data.operation != tc.operation ||
				data.hash != tc.hash || data.independentDefinitions != tc.independentDefinitions || data.draftOnly != tc.draftOnly {
				t.Fatalf("template capture returned %d with operation %q: %s", response.Code, data.operation, response.Body)
			}
		})
	}
}
