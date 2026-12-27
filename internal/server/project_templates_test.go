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

type projectTemplateTestStore struct {
	configurationTestStore
	actor         definitionbiz.Actor
	template      string
	draft         configmodel.SaveProjectTemplateDraftInput
	published     int64
	publishedAuto bool
	previewed     int64
	validated     int64
	validationErr error
}

func (s *projectTemplateTestStore) TemplateDrafts(_ context.Context, actor definitionbiz.Actor) ([]definitionbiz.ProjectTemplateDraftSummary, error) {
	s.actor = actor
	return nil, nil
}

func (s *projectTemplateTestStore) TemplateDraft(_ context.Context, actor definitionbiz.Actor, template string) (definitionbiz.ProjectTemplateDraft, error) {
	s.actor, s.template = actor, template
	return definitionbiz.ProjectTemplateDraft{}, nil
}

func (s *projectTemplateTestStore) SaveTemplateDraft(_ context.Context, actor definitionbiz.Actor, template string, draft definitionbiz.SaveProjectTemplateDraftInput) (definitionbiz.ProjectTemplateDraft, error) {
	s.actor, s.template, s.draft = actor, template, draft
	return definitionbiz.ProjectTemplateDraft{}, nil
}

func (s *projectTemplateTestStore) PublishTemplateDraft(_ context.Context, actor definitionbiz.Actor, template string, input definitionbiz.PublishProjectTemplateDraftInput) (definitionbiz.ProjectTemplateRelease, error) {
	s.actor, s.template, s.published = actor, template, input.DraftRevision
	s.publishedAuto = input.AutoUpgradeUnfinished
	return definitionbiz.ProjectTemplateRelease{}, nil
}

func (s *projectTemplateTestStore) ValidateTemplateDraftPublication(_ context.Context, actor definitionbiz.Actor, template string, revision int64) (definitionbiz.ProjectTemplatePublicationPreview, error) {
	s.actor, s.template, s.validated = actor, template, revision
	return definitionbiz.ProjectTemplatePublicationPreview{DraftRevision: revision, CanPublish: false,
		Issues: []configmodel.TemplatePublicationIssue{
			{Code: "invalid_module_type", Message: "Missing type", Location: &configmodel.TemplatePublicationLocation{Section: "modules", ID: "project-nav", Name: "Project nav"}},
			{Code: "invalid_workflow_role", Message: "Missing role", Location: &configmodel.TemplatePublicationLocation{Section: "workflows", ID: "review", ItemID: "verification"}},
		}}, s.validationErr
}

func (s *projectTemplateTestStore) TemplateReleases(_ context.Context, actor definitionbiz.Actor, template string) ([]definitionbiz.Template, error) {
	s.actor, s.template = actor, template
	return []definitionbiz.Template{{ID: template, Name: "Reusable", Revision: 2}}, nil
}

func (s *projectTemplateTestStore) TemplateRelease(_ context.Context, actor definitionbiz.Actor, template string, revision int64) (definitionbiz.ProjectTemplateRelease, error) {
	s.actor, s.template, s.previewed = actor, template, revision
	return definitionbiz.ProjectTemplateRelease{}, nil
}

func TestProjectTemplateRoutes(t *testing.T) {
	const templates = "/open/v1/templates"
	const template = templates + "/configured"
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		method, path, body, contains string
		status                       int
	}{
		{http.MethodPost, templates, `{"projectId":"source","capturePreviewHash":"` + templateCaptureTestHash + `","name":"Reusable","draftOnly":true}`, `"id":"local-template"`, 201},
		{http.MethodGet, templates + "/drafts", "", `"items":[]`, 200},
		{http.MethodGet, template + "/draft", "", "", 200},
		{http.MethodPut, template + "/draft", `{"draftRevision":1,"name":"Reusable","projectId":"source","capturePreviewHash":"` + templateCaptureTestHash + `","modules":[]}`, "", 200},
		{http.MethodPut, template + "/draft", `{"draftRevision":2,"name":"Reusable","modules":[{"typeId":"feature","TypeId":"task"}]}`, "invalid_json", 400},
		{http.MethodPut, template + "/draft", `{"draftRevision":2,"name":"Reusable","sharedViews":null}`, "invalid_json", 400},
		{http.MethodPost, template + "/draft:publish", `{"draftRevision":0}`, "invalid_revision", 400},
		{http.MethodPost, template + "/draft:publish", `{"draftRevision":3,"autoUpgradeUnfinished":true}`, "", 200},
		{http.MethodGet, template + "/releases", "", `"revision":2`, 200},
		{http.MethodGet, template + "/releases/latest", "", "invalid_revision", 400},
		{http.MethodGet, template + "/releases/2", "", "", 200},
		{http.MethodPost, "/open/v1/projects", `{"name":"Project","spaceId":"space-a","templateRevision":2}`, "invalid_template_revision", 400},
		{http.MethodPost, "/open/v1/projects", `{"name":"Project","templateId":"software","templateParts":null}`, "invalid_json", 400},
		{http.MethodPost, "/open/v1/projects", `{"name":"Project","templateId":"software","includeSampleData":"yes"}`, "invalid_json", 400},
		{http.MethodPost, "/open/v1/projects", `{"name":"Project","spaceId":"space-a","templateId":"software","templateRevision":1,"templateParts":[],"includeSampleData":true}`, `"id":"new-project"`, 201},
	} {
		request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		if test.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s: got %d %q, want %d containing %q", test.method, test.path, response.Code, response.Body, test.status, test.contains)
		}
	}
	if data.template != "configured" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" ||
		!data.newTemplate.DraftOnly || data.newTemplate.CapturePreviewHash != templateCaptureTestHash ||
		data.draft.CapturePreviewHash != templateCaptureTestHash || data.draft.DraftRevision != 1 || data.draft.ProjectID != "source" ||
		data.draft.Modules == nil || len(*data.draft.Modules) != 0 || data.draft.SharedViews != nil ||
		data.published != 3 || !data.publishedAuto || data.previewed != 2 || data.newProject.TemplateRevision != 1 || !data.newProject.IncludeSampleData ||
		data.newProject.TemplateParts == nil || len(*data.newProject.TemplateParts) != 0 {
		t.Fatalf("template command was not forwarded correctly: %+v", data)
	}
}

func TestSpaceAuthoredProjectTemplateRoutes(t *testing.T) {
	const templates = "/open/v1/templates"
	const draft = templates + "/configured/draft"
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, templates, `{"name":"No project","spaceId":"space"}`, 400},
		{http.MethodPost, templates, `{"name":"Mixed","projectId":"source","capturePreviewHash":"` + templateCaptureTestHash + `","spaceId":"space","draftOnly":true}`, 400},
		{http.MethodPost, templates, `{"name":"No project","spaceId":"space","draftOnly":true}`, 201},
		{http.MethodPut, draft, `{"name":"No project","draftRevision":1,"modules":[]}`, 200},
	} {
		request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status {
			t.Fatalf("%s %s: got %d %q, want %d", test.method, test.path, response.Code, response.Body.String(), test.status)
		}
	}
	created, saved := data.newTemplate, data.draft
	if created.ProjectID != "" || created.SpaceID != "space" || !created.DraftOnly || saved.ProjectID != "" || saved.Modules == nil {
		t.Fatalf("space template commands were not forwarded: %+v / %+v", created, saved)
	}
}

func TestProjectTemplateDefinitionDraftRoutes(t *testing.T) {
	const templates = "/open/v1/templates"
	const draft = templates + "/configured/draft"
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, templates, `{"name":"Captured","projectId":"source","capturePreviewHash":"` + templateCaptureTestHash + `","draftOnly":true}`, http.StatusCreated},
		{http.MethodPost, templates, `{"name":"Blank","spaceId":"space","draftOnly":true}`, http.StatusCreated},
		{http.MethodPut, draft, `{"name":"Independent","draftRevision":1,"definition":{"fields":[],"Fields":[]}}`, http.StatusBadRequest},
		{http.MethodPut, draft, `{"name":"Independent","draftRevision":1,"definition":{"fields":[{"id":"quantity","key":"quantity","name":"Quantity","kind":"number"}],"types":[{"id":"issue","key":"issue","name":"Issue","workflowSelectionRules":[{"id":"choose","workflowId":"flow","businessLineKey":"portfolio"}],"roleDefaultRules":[{"id":"assign","roleId":"owner","bindingKey":"portfolio-owner","businessLineKey":"portfolio"}]}]}}`, http.StatusOK},
	} {
		request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status {
			t.Fatalf("%s %s: got %d %q, want %d", test.method, test.path, response.Code, response.Body.String(), test.status)
		}
	}
	created, saved := data.newTemplate, data.draft
	if !created.DraftOnly || created.SpaceID != "space" ||
		saved.DraftRevision != 1 || saved.Definition == nil || len(saved.Definition.Fields) != 1 || len(saved.Definition.Types) != 1 ||
		saved.Definition.Fields[0].ID != "quantity" {
		t.Fatalf("template definition commands were not forwarded: %+v / %+v", created, saved)
	}
	kind := saved.Definition.Types[0]
	if len(kind.WorkflowSelectionRules) != 1 || kind.WorkflowSelectionRules[0].BusinessLineKey != "portfolio" ||
		len(kind.RoleDefaultRules) != 1 || kind.RoleDefaultRules[0].BusinessLineKey != "portfolio" {
		t.Fatalf("business line routing rules were not forwarded: %+v", kind)
	}
}

func TestBusinessLineFormTemplateDraftTransport(t *testing.T) {
	const path = "/open/v1/templates/configured/draft"
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, tc := range []struct {
		form   string
		status int
	}{
		{`null`, http.StatusBadRequest},
		{`{"createMode":"optional","CreateMode":"hidden"}`, http.StatusBadRequest},
		{`{"createMode":"optional","requiredWhen":{"fieldId":"urgent","equals":null}}`, http.StatusBadRequest},
		{`{"createMode":"optional","unknown":false}`, http.StatusBadRequest},
		{`{"createMode":"optional","requiredWhen":{"fieldId":"urgent","equals":true},"defaultRoutingKey":"delivery"}`, http.StatusOK},
	} {
		payload := `{"name":"Configured","draftRevision":1,"definition":{"types":[{"id":"issue","key":"issue","name":"Issue","businessLineForm":` +
			tc.form + `}]}}`
		response := serveBusinessLineRequest(server, http.MethodPut, path, "", payload)
		if response.Code != tc.status || (tc.status == http.StatusBadRequest && data.draft.Definition != nil) {
			t.Fatalf("policy %s returned %d: %s", tc.form, response.Code, response.Body)
		}
	}
	policy := data.draft.Definition.Types[0].BusinessLineForm
	if policy == nil || policy.CreateMode != "optional" || policy.DefaultRoutingKey != "delivery" ||
		policy.RequiredWhen == nil || policy.RequiredWhen.FieldID != "urgent" || string(policy.RequiredWhen.Equals) != "true" {
		t.Fatalf("business line policy did not reach the store: %+v", policy)
	}
}

func TestBusinessLineFilterTemplateDraftTransport(t *testing.T) {
	const path = "/open/v1/templates/configured/draft"
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, tc := range []struct {
		filter string
		status int
	}{
		{`null`, http.StatusBadRequest},
		{`{"lineIds":[],"includeUnassigned":null}`, http.StatusBadRequest},
		{`{"routingKeys":["studio"],"includeDescendants":true}`, http.StatusOK},
	} {
		payload := `{"name":"Configured","draftRevision":1,"sharedViews":[{"sourceId":"work","name":"Work","visibility":"shared","mode":"list","businessLineFilter":` + tc.filter + `}]}`
		response := serveBusinessLineRequest(server, http.MethodPut, path, "", payload)
		if response.Code != tc.status {
			t.Fatalf("shared view filter %s: %d %s", tc.filter, response.Code, response.Body)
		}
	}
	if data.draft.SharedViews == nil || len(*data.draft.SharedViews) != 1 {
		t.Fatalf("template shared views lost: %+v", data.draft)
	}
	filter := (*data.draft.SharedViews)[0].BusinessLineFilter
	if filter == nil || len(filter.RoutingKeys) != 1 || filter.RoutingKeys[0] != "studio" || !filter.IncludeDescendants {
		t.Fatalf("portable filter lost: %+v", filter)
	}
}

func TestFormulaViewTemplateDraftTransport(t *testing.T) {
	const path = "/open/v1/templates/configured/draft"
	const prefix = `{"name":"Configured","draftRevision":1,"sharedViews":[{"sourceId":"review","name":"Review","visibility":"shared","mode":"list"`
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	save := func(settings string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(prefix+settings+`}]}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	for _, invalid := range []string{
		`,"filter":{"fieldId":"score","operator":"is_empty"}`,
		`,"typeId":"issue","formulaSort":{"fieldId":"score","direction":"desc","Direction":"asc"}`,
		`,"typeId":"issue","filter":{"fieldId":"score","operator":"is_empty","value":null}`,
		`,"typeId":"issue","scope":"fixed"`,
		`,"typeId":"issue","recordIds":[]`,
		`,"access":{"mode":"project","grants":[]}`,
	} {
		res := save(invalid)
		if res.Code != http.StatusBadRequest || data.draft.SharedViews != nil {
			t.Fatalf("invalid template view settings reached storage: HTTP %d %s", res.Code, res.Body)
		}
	}
	res := save(`,"typeId":"issue","scope":"condition","filter":{"fieldId":"score","operator":"is_empty"},"formulaSort":{"fieldId":"score","direction":"asc"}`)
	if res.Code != http.StatusOK || data.draft.SharedViews == nil || len(*data.draft.SharedViews) != 1 {
		t.Fatalf("portable template view settings were not saved: HTTP %d %s", res.Code, res.Body)
	}
	view := (*data.draft.SharedViews)[0]
	if view.SourceID != "review" || view.TypeID != "issue" || view.Filter == nil || view.Filter.FieldID != "score" || view.Filter.Operator != "is_empty" ||
		view.FormulaSort == nil || view.FormulaSort.FieldID != "score" || view.FormulaSort.Direction != "asc" {
		t.Fatalf("portable template view settings were dropped: %+v", view)
	}
}

func TestProjectTemplatePublicationValidationRoute(t *testing.T) {
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		name, body, contains string
		status               int
		validated            int64
		failure              error
	}{
		{"missing revision", `{}`, `invalid_revision`, http.StatusBadRequest, 0, nil},
		{"unknown property", `{"draftRevision":3,"publish":true}`, `invalid_json`, http.StatusBadRequest, 0, nil},
		{"stale revision", `{"draftRevision":1}`, `stale_template_draft`, http.StatusConflict, 1,
			&errs.Error{Status: http.StatusConflict, Code: "stale_template_draft", Message: "Draft was updated"}},
		{"publication blockers", `{"draftRevision":3}`, `"canPublish":false,"issues":[{"code":"invalid_module_type","message":"Missing type","location":{"section":"modules","id":"project-nav","name":"Project nav"}},{"code":"invalid_workflow_role","message":"Missing role","location":{"section":"workflows","id":"review","itemId":"verification"}}]`, http.StatusOK, 3, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			data.validated, data.validationErr = 0, test.failure
			request := httptest.NewRequest(http.MethodPost, "/open/v1/templates/configured/draft:validate", strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) || data.validated != test.validated || data.published != 0 {
				t.Fatalf("unexpected validation response %d %q (checked revision %d and published %d)", response.Code, response.Body.String(), data.validated, data.published)
			}
		})
	}
	if data.template != "configured" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" {
		t.Fatalf("validation did not forward the template and member: %+v", data)
	}
}

const clearFieldAutomationPresetJSON = `{"id":"clear-note","name":"Clear note","trigger":{"eventType":"work_item.created","typeId":"task"},"conditionMatch":"all","conditions":[],"actions":[{"kind":"set_fields","values":{"notes":null}}]}`

func TestProjectTemplateDraftAutomationJSON(t *testing.T) {
	data := &projectTemplateTestStore{}
	server := signedInTestServer(t, data)
	const prefix = `{"name":"Template","draftRevision":1,"automationTemplates":`
	const valid = clearFieldAutomationPresetJSON
	for _, tc := range []struct {
		name, presets string
		status        int
	}{
		{"clear field", `[` + valid + `]`, http.StatusOK},
		{"invalid condition match", `[` + strings.Replace(valid, `"conditionMatch":"all"`, `"conditionMatch":"invalid"`, 1) + `]`, http.StatusBadRequest},
		{"empty actions", `[` + strings.Replace(valid, `[{"kind":"set_fields","values":{"notes":null}}]`, `[]`, 1) + `]`, http.StatusBadRequest},
		{"source identity", `[{"installationId":"source",` + valid[1:] + `]`, http.StatusBadRequest},
		{"runtime enabled flag", `[{"enabled":true,` + valid[1:] + `]`, http.StatusBadRequest},
		{"duplicate assignment", `[` + strings.Replace(valid, `"notes":null`, `"notes":null,"notes":"replacement"`, 1) + `]`, http.StatusBadRequest},
		{"aliased trigger property", `[` + strings.Replace(valid, `"eventType"`, `"EventType"`, 1) + `]`, http.StatusBadRequest},
		{"null section", `null`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, "/open/v1/templates/configured/draft", strings.NewReader(prefix+tc.presets+`}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("got %d %q, want %d", response.Code, response.Body.String(), tc.status)
			}
		})
	}
	if data.draft.AutomationTemplates == nil || len(*data.draft.AutomationTemplates) != 1 ||
		len((*data.draft.AutomationTemplates)[0].Actions) != 1 || string((*data.draft.AutomationTemplates)[0].Actions[0].Values["notes"]) != "null" {
		t.Fatalf("clear-field preset was not forwarded to storage: %+v", data.draft.AutomationTemplates)
	}
}
