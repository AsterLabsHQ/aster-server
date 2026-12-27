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

const templateCaptureTestHash = "a16e66e215d2976197aa1f3056c68e5cb1c5d9857d9d7c99789007bf7c9e9fed"

type projectTemplateCaptureHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	caller    definitionbiz.Actor
	operation string
	projectID string
	hash      string
	draftOnly bool
}

func (s *projectTemplateCaptureHTTPStore) PreviewProjectTemplateCapture(_ context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectTemplateCapturePreview, error) {
	s.caller, s.operation, s.projectID = actor, "preview", projectID
	if projectID == "member-only" {
		return definitionbiz.ProjectTemplateCapturePreview{}, &errs.Error{Status: 403, Code: "project_admin_required", Message: "project administrator required"}
	}
	return definitionbiz.ProjectTemplateCapturePreview{ProjectID: projectID, SourceProjectConfigRevision: 8,
		PreviewHash: templateCaptureTestHash, SpaceID: "production", Definition: &configmodel.ProjectDefinition{Revision: 1}}, nil
}

func (s *projectTemplateCaptureHTTPStore) CreateTemplate(_ context.Context, actor definitionbiz.Actor, input definitionbiz.CreateTemplateInput) (definitionbiz.Template, error) {
	s.caller, s.operation, s.projectID, s.hash = actor, "create", input.ProjectID, input.CapturePreviewHash
	s.draftOnly = input.DraftOnly
	return definitionbiz.Template{ID: "new-template", Name: input.Name},
		captureConfirmationFixtureError(input.CapturePreviewHash)
}

func (s *projectTemplateCaptureHTTPStore) SaveTemplateDraft(_ context.Context, actor definitionbiz.Actor, _ string, input definitionbiz.SaveProjectTemplateDraftInput) (definitionbiz.ProjectTemplateDraft, error) {
	s.caller, s.operation, s.projectID, s.hash = actor, "save", input.ProjectID, input.CapturePreviewHash
	return definitionbiz.ProjectTemplateDraft{ProjectTemplateDraftSummary: configmodel.ProjectTemplateDraftSummary{
		ProjectID: input.ProjectID, SourceProjectConfigRevision: 8, DraftRevision: input.DraftRevision + 1,
	}}, captureConfirmationFixtureError(input.CapturePreviewHash)
}

func captureConfirmationFixtureError(hash string) error {
	if hash != templateCaptureTestHash {
		return &errs.Error{Status: 409, Code: "stale_template_capture_preview", Message: "the project capture preview changed"}
	}
	return nil
}

func TestProjectTemplateCapturePreviewRoute(t *testing.T) {
	const projects = "/open/v1/projects/"
	for _, tc := range []struct {
		name, token, projectID, query, contains string
		status                                  int
		called                                  bool
	}{
		{name: "requires credentials", projectID: "source", status: 401, contains: `"unauthenticated"`},
		{name: "application forbidden", projectID: "source", token: oauthTestAccessToken, status: 403, contains: `"application_operation_forbidden"`},
		{name: "member without administration", projectID: "member-only", token: testToken, status: 403, contains: `"project_admin_required"`, called: true},
		{name: "preview", projectID: "source", token: testToken, status: 200, contains: `"previewHash":"` + templateCaptureTestHash + `"`, called: true},
		{name: "takes no query", projectID: "source", token: testToken, query: "?unexpected=true", status: 400, contains: `"invalid_query"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectTemplateCaptureHTTPStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(http.MethodGet, projects+tc.projectID+"/template-capture-preview"+tc.query, nil)
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("capture preview returned %d: %s", response.Code, response.Body)
			}
			if (data.operation == "preview") != tc.called || (tc.called && (data.projectID != tc.projectID || data.caller.MemberID() != "member" ||
				data.caller.TenantID() != "tenant" || data.caller.RequestID != response.Header().Get("X-Request-ID"))) {
				t.Fatalf("capture preview used wrong request scope: %+v", data)
			}
			if tc.status == 200 && !strings.Contains(response.Body.String(), `"sourceProjectConfigRevision":8`) {
				t.Fatalf("preview response lost source revision: %s", response.Body)
			}
			if tc.status == 200 && !strings.Contains(response.Body.String(), `"definition":{`) {
				t.Fatalf("preview lost the captured definition: %s", response.Body)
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
		draftOnly                                           bool
	}{
		{name: "missing create hash", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source"}`, contains: `"invalid_template_capture_preview"`, status: 400},
		{name: "empty project on create", method: http.MethodPost, path: create, body: `{"name":"Template","spaceId":"production","draftOnly":true,"projectId":""}`, contains: `"invalid_json"`, status: 400},
		{name: "confirmed create", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source"` + confirmation + `}`, operation: "create", hash: templateCaptureTestHash, contains: `"id":"new-template"`, status: 201},
		{name: "confirmed draft capture", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","draftOnly":true` + confirmation + `}`, operation: "create", hash: templateCaptureTestHash, contains: `"id":"new-template"`, status: 201, draftOnly: true},
		{name: "unknown capture field", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","unexpected":true` + confirmation + `}`, contains: `"invalid_json"`, status: 400},
		{name: "capture inherits home space", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","spaceId":"override","draftOnly":true` + confirmation + `}`, contains: `"invalid_template_source"`, status: 400},
		{name: "stale create", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source"` + stale + `}`, operation: "create", hash: staleHash, contains: `"stale_template_capture_preview"`, status: 409},
		{name: "unpaired create", method: http.MethodPost, path: create, body: `{"name":"Template","spaceId":"production","draftOnly":true` + confirmation + `}`, contains: `"invalid_template_capture_preview"`, status: 400},
		{name: "malformed create hash", method: http.MethodPost, path: create, body: `{"name":"Template","projectId":"source","capturePreviewHash":""}`, contains: `"invalid_json"`, status: 400},
		{name: "missing draft hash", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source"}`, contains: `"invalid_template_capture_preview"`, status: 400},
		{name: "empty project on draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":""}`, contains: `"invalid_json"`, status: 400},
		{name: "confirmed draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source"` + confirmation + `}`, operation: "save", hash: templateCaptureTestHash, contains: `"sourceProjectConfigRevision":8`, status: 200},
		{name: "stale draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source"` + stale + `}`, operation: "save", hash: staleHash, contains: `"stale_template_capture_preview"`, status: 409},
		{name: "unpaired draft", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1` + confirmation + `}`, contains: `"invalid_template_capture_preview"`, status: 400},
		{name: "uppercase draft hash", method: http.MethodPut, path: draft, body: `{"name":"Template","draftRevision":1,"projectId":"source","capturePreviewHash":"` + strings.ToUpper(templateCaptureTestHash) + `"}`, contains: `"invalid_json"`, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &projectTemplateCaptureHTTPStore{}
			server := testServer(t, data)
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+testToken)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) || data.operation != tc.operation ||
				data.hash != tc.hash || data.draftOnly != tc.draftOnly {
				t.Fatalf("template capture returned %d with operation %q: %s", response.Code, data.operation, response.Body)
			}
		})
	}
}
