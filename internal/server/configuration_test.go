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
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type configurationTestStore struct {
	definitionTestService
	workitembiz.Repo
	published   configmodel.ProjectContentInput
	newProject  configmodel.CreateProjectInput
	preview     configmodel.CreateProjectInput
	newTemplate configmodel.CreateTemplateInput
	deleted     workitemmodel.Link
	updated     workitembiz.UpdateWorkItemInput
}

func (s *configurationTestStore) Config(_ context.Context, _ definitionbiz.Actor, projectID string) (definitionbiz.ProjectConfig, error) {
	if projectID == "member-only" {
		return definitionbiz.ProjectConfig{}, &errs.Error{Status: http.StatusForbidden, Code: "project_admin_required", Message: "administrator only"}
	}
	return definitionbiz.ProjectConfig{Revision: 2, Types: []configmodel.Type{}, Relations: []configmodel.Relation{}}, nil
}

func (s *configurationTestStore) PublishConfig(_ context.Context, _ definitionbiz.Actor, _ string, input definitionbiz.ProjectContentInput) (definitionbiz.ProjectConfig, error) {
	s.published = input
	if input.Revision != 2 {
		return definitionbiz.ProjectConfig{}, &errs.Error{Status: http.StatusConflict, Code: "stale_config_revision", Message: "reload configuration"}
	}
	return definitionbiz.ProjectConfig{Revision: input.Revision + 1, Modules: input.Modules, AutomationTemplates: input.AutomationTemplates}, nil
}

func (s *configurationTestStore) Templates(context.Context, definitionbiz.Actor) ([]definitionbiz.Template, error) {
	return []definitionbiz.Template{{ID: "software", Name: "软件研发"}}, nil
}

func (s *configurationTestStore) CreateTemplate(_ context.Context, _ definitionbiz.Actor, input definitionbiz.CreateTemplateInput) (definitionbiz.Template, error) {
	s.newTemplate = input
	return definitionbiz.Template{ID: "local-template", Name: input.Name}, nil
}

func (s *configurationTestStore) CreateProject(_ context.Context, _ definitionbiz.Actor, input definitionbiz.CreateProjectInput) (definitionbiz.Project, error) {
	s.newProject = input
	return definitionbiz.Project{ID: "new-project", Name: input.Name}, nil
}

func (s *configurationTestStore) PreviewProjectCreation(_ context.Context, _ definitionbiz.Actor, input definitionbiz.CreateProjectInput) (definitionbiz.ProjectCreationPreview, error) {
	s.preview = input
	return definitionbiz.ProjectCreationPreview{TemplateID: input.TemplateID, TemplateRevision: 2, CanCreate: true,
		PreviewHash: strings.Repeat("a", 64)}, nil
}

func TestProjectCreationPreviewRoute(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	for _, tc := range []struct {
		path, body, contains string
		status               int
	}{
		{"/open/v1/projects:preview", `{"name":"项目","templateId":"same-template","spaceId":"same-space"}`, `"canCreate":true`, http.StatusOK},
		{"/open/v1/projects:preview", `{"name":"项目","previewHash":"invalid"}`, "invalid_json", http.StatusBadRequest},
		{"/open/v1/projects:preview", `{"name":"项目","templateId":"bad id"}`, "invalid_identifier", http.StatusBadRequest},
		{"/open/v1/projects", `{"name":"项目","spaceId":"space-a","previewHash":"` + strings.Repeat("a", 64) + `"}`, `"id":"new-project"`, http.StatusCreated},
		{"/open/v1/projects", `{"name":"项目"}`, "project_space_required", http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
			t.Fatalf("%s: got HTTP %d %s, want %d %s", tc.path, response.Code, response.Body, tc.status, tc.contains)
		}
	}
	if data.preview.SpaceID != "same-space" || data.preview.TemplateID != "same-template" || data.preview.IdempotencyKey != "" ||
		data.newProject.PreviewHash != strings.Repeat("a", 64) {
		t.Fatalf("creation and preview inputs were not kept distinct: %+v, %+v", data.preview, data.newProject)
	}
}

func TestProjectCreationGroupMappingsRoutes(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	const input = `{"name":"项目","spaceId":"space-a","templateId":"source","groupMappings":{"group-A":"target","group-a":"different"}`
	hash := strings.Repeat("a", 64)
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/open/v1/projects:preview", input + `}`, http.StatusOK},
		{"/open/v1/projects", input + `,"previewHash":"` + hash + `"}`, http.StatusCreated},
		{"/open/v1/projects:preview", input + `,"previewHash":"` + hash + `"}`, http.StatusBadRequest},
		{"/open/v1/projects:preview", `{"name":"项目","groupMappings":{"same":"one","same":"two"}}`, http.StatusBadRequest},
		{"/open/v1/projects", `{"name":"项目","groupMappings":{"source":null}}`, http.StatusBadRequest},
		{"/open/v1/projects:preview", `{"name":"项目","groupMappings":["source","target"]}`, http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("%s %s: got HTTP %d %s, want %d", tc.path, tc.body, response.Code, response.Body, tc.status)
		}
	}
	for _, received := range []configmodel.CreateProjectInput{data.preview, data.newProject} {
		if len(received.GroupMappings) != 2 || received.GroupMappings["group-A"] != "target" ||
			received.GroupMappings["group-a"] != "different" {
			t.Fatalf("permission-group mappings lost: %+v", received)
		}
	}
	if data.preview.PreviewHash != "" || data.newProject.PreviewHash != hash {
		t.Fatal("preview and creation must receive distinct confirmation sources")
	}
}

func TestCreateTemplateFromPublishedRevisionRoute(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	cases := []struct {
		body   string
		status int
	}{
		{`{"spaceId":"space-a","name":"变体","draftOnly":true,"sourceTemplateId":"source-template","sourceTemplateRevision":2}`, http.StatusCreated},
		{`{"spaceId":"space-a","name":"变体","draftOnly":true,"sourceTemplateId":"source-template"}`, http.StatusBadRequest},
		{`{"spaceId":"space-a","name":"变体","draftOnly":true,"sourceTemplateRevision":0}`, http.StatusBadRequest},
		{`{"spaceId":"space-a","name":"变体","draftOnly":true,"sourceTemplateId":"","sourceTemplateRevision":2}`, http.StatusBadRequest},
		{`{"spaceId":"space-a","name":"变体","sourceTemplateId":"source-template","sourceTemplateRevision":2}`, http.StatusBadRequest},
		{`{"spaceId":"space-a","name":"变体","draftOnly":true,"projectId":"other-project","capturePreviewHash":"` + templateCaptureTestHash + `","sourceTemplateId":"source-template","sourceTemplateRevision":2}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		data.newTemplate = configmodel.CreateTemplateInput{}
		request := httptest.NewRequest(http.MethodPost, "/open/v1/templates", strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("%s: got HTTP %d %s, want %d", tc.body, response.Code, response.Body, tc.status)
		}
		if tc.status == http.StatusCreated {
			if data.newTemplate.SpaceID != "space-a" || data.newTemplate.SourceTemplateID != "source-template" || data.newTemplate.SourceTemplateRevision != 2 || !data.newTemplate.DraftOnly {
				t.Fatalf("template derivation input lost: %+v", data.newTemplate)
			}
		} else if data.newTemplate.Name != "" || !strings.Contains(response.Body.String(), "invalid_template_source") {
			t.Fatalf("invalid request reached storage or did not return the template source error: %s, %+v", response.Body, data.newTemplate)
		}
	}
}

func (s *configurationTestStore) DeleteLink(_ context.Context, _ workitembiz.Actor, _ string, link workitemmodel.Link) error {
	s.deleted = link
	return nil
}

func (s *configurationTestStore) UpdateWorkItem(_ context.Context, _ workitembiz.Actor, _ string, recordID string, input workitembiz.UpdateWorkItemInput) (workitembiz.Record, error) {
	s.updated = input
	return workitembiz.Record{ID: recordID, Status: *input.Status, WorkItemRevision: input.Revision}, nil
}

func TestConfigurationAndTemplateRoutes(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	cases := []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{http.MethodGet, "/open/v1/projects/project/configuration", "", http.StatusOK, `"revision":2`},
		{http.MethodGet, "/open/v1/projects/member-only/configuration", "", http.StatusForbidden, "project_admin_required"},
		{http.MethodPut, "/open/v1/projects/project/configuration", `{"revision":1,"modules":[]}`, http.StatusConflict, "stale_config_revision"},
		{http.MethodPut, "/open/v1/projects/project/configuration", `{"modules":[]}`, http.StatusBadRequest, "invalid_configuration"},
		{http.MethodPut, "/open/v1/projects/project/configuration", `{"revision":2,"types":[],"relations":[]}`, http.StatusBadRequest, "invalid_json"},
		{http.MethodPut, "/open/v1/projects/project/configuration", `{"revision":2,"modules":[{"id":"board","typeId":"story","name":"需求"}]}`, http.StatusOK, `"revision":3`},
		{http.MethodGet, "/open/v1/templates", "", http.StatusOK, `"items":[{"id":"software"`},
		{http.MethodPost, "/open/v1/templates", `{"projectId":"project","capturePreviewHash":"` + templateCaptureTestHash + `","name":"交付模板"}`, http.StatusCreated, `"id":"local-template"`},
		{http.MethodPost, "/open/v1/projects", `{"templateId":"local-template","name":"新项目","spaceId":"space-a"}`, http.StatusCreated, `"id":"new-project"`},
		{http.MethodPatch, "/open/v1/projects/project/records/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"awaiting-review","values":{"priority":null}}`, http.StatusOK, `"status":"awaiting-review"`},
		{http.MethodDelete, "/open/v1/projects/project/links/implements/" + httpTestRecordID + "/" + httpTestPeerRecordID, "", http.StatusNoContent, ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.contains) || res.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s: got HTTP %d %q, want HTTP %d containing %q and request correlation", tc.method, tc.path, res.Code, res.Body.String(), tc.status, tc.contains)
		}
		if tc.status == http.StatusNoContent && res.Body.Len() != 0 {
			t.Fatal("delete returned a body")
		}
	}
	if data.newTemplate.ProjectID != "project" || data.newTemplate.CapturePreviewHash != templateCaptureTestHash || data.newProject.TemplateID != "local-template" || data.newProject.SpaceID != "space-a" {
		t.Fatalf("template or project input lost: %#v %#v", data.newTemplate, data.newProject)
	}
	if len(data.published.Modules) != 1 || data.published.Modules[0].TypeID != "story" {
		t.Fatalf("project content input lost: %#v", data.published)
	}
	if data.deleted != (workitemmodel.Link{RelationID: "implements", SourceID: httpTestRecordID, TargetID: httpTestPeerRecordID}) {
		t.Fatalf("unexpected link: %#v", data.deleted)
	}
	if data.updated.Status == nil || *data.updated.Status != "awaiting-review" || string(data.updated.Values["priority"]) != "null" {
		t.Fatalf("record update input lost: %#v", data.updated)
	}
}

func TestProjectConfigurationAutomationJSON(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	const prefix = `{"revision":2,`
	for _, tc := range []struct {
		content string
		status  int
	}{
		{`"automationTemplates":[` + clearFieldAutomationPresetJSON + `]`, http.StatusOK},
		{`"automationTemplates":[` + strings.Replace(clearFieldAutomationPresetJSON, `"notes":null`, `"notes":null,"notes":"replacement"`, 1) + `]`, http.StatusBadRequest},
		{`"automationTemplateſ":[` + clearFieldAutomationPresetJSON + `]`, http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/configuration", strings.NewReader(prefix+tc.content+`}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("got %d %q, want %d", response.Code, response.Body.String(), tc.status)
		}
	}
	if presets := data.published.AutomationTemplates; len(presets) != 1 || len(presets[0].Actions) != 1 || string(presets[0].Actions[0].Values["notes"]) != "null" {
		t.Fatalf("clear-field preset was not forwarded to storage: %+v", presets)
	}
}

func TestProjectCreationIdempotencyHeader(t *testing.T) {
	for _, test := range []struct {
		name   string
		keys   []string
		status int
		value  string
	}{
		{name: "omitted", status: http.StatusCreated},
		{name: "supplied", keys: []string{"project-retry.1"}, status: http.StatusCreated, value: "project-retry.1"},
		{name: "malformed", keys: []string{"invalid key"}, status: http.StatusBadRequest},
		{name: "repeated", keys: []string{"repeat", "repeat"}, status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := &configurationTestStore{}
			server := signedInTestServer(t, data)
			request := httptest.NewRequest(http.MethodPost, "/open/v1/projects", strings.NewReader(`{"name":"New project","spaceId":"space-a"}`))
			request.Header.Set("Content-Type", "application/json")
			for _, key := range test.keys {
				request.Header.Add("Idempotency-Key", key)
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != test.status || data.newProject.IdempotencyKey != test.value ||
				(data.newProject.Name != "") != (test.status == http.StatusCreated) {
				t.Fatalf("unexpected project creation request: %d %s %#v", response.Code, response.Body, data.newProject)
			}
		})
	}
}

func TestProjectCreationRejectsAmbiguousProperties(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	for _, body := range []string{
		`{"name":"Project","spaceId":"space-a","\u017fpaceId":"space-b"}`,
		`{"name":"Project","templateId":"blank","TemplateId":"software"}`,
		`{"name":"Project","idempotencyKey":"body-key"}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", "retry")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_json") || data.newProject.Name != "" {
			t.Fatalf("ambiguous request reached project creation: %d %s", response.Code, response.Body)
		}
	}
}

func TestPublishProjectModules(t *testing.T) {
	data := &configurationTestStore{}
	server := signedInTestServer(t, data)
	const route = "/open/v1/projects/project/configuration"
	cases := []struct {
		name    string
		modules string
		omitted bool
		length  int
	}{
		{name: "omitted", omitted: true},
		{name: "cleared", modules: `,"modules":[]`},
		{name: "ordered entries", modules: `,"modules":[
			{"id":"waiting","typeId":"order","name":"待处理采购","icon":"list","defaultViewId":"queue"},
			{"id":"closed","typeId":"order","name":"历史采购","hidden":true}
		]`, length: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"revision":2` + tc.modules + `}`
			req := httptest.NewRequest(http.MethodPut, route, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			server.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				t.Fatalf("publish got %d: %s", res.Code, res.Body)
			}
			modules := data.published.Modules
			if (modules == nil) != tc.omitted || len(modules) != tc.length {
				t.Fatalf("module input lost: %#v", modules)
			}
			if tc.length > 0 && (modules[0].ID != "waiting" || modules[0].TypeID != "order" ||
				modules[0].DefaultViewID != "queue" || modules[0].Icon != "list" ||
				modules[1].ID != "closed" || !modules[1].Hidden) {
				t.Fatalf("module order or properties lost: %#v", modules)
			}
		})
	}
}
