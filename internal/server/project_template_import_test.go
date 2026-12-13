package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

type projectTemplateImportTestStore struct {
	definitionTestService
	actor  definitionbiz.Actor
	target string
	input  configmodel.ProjectTemplateImportInput
	hash   string
	calls  int
}

func (s *projectTemplateImportTestStore) PreviewProjectTemplateImport(_ context.Context, actor definitionbiz.Actor, target string, input definitionbiz.ProjectTemplateImportInput) (definitionbiz.ProjectTemplateImportPreview, error) {
	s.actor, s.target, s.input = actor, target, input
	s.calls++
	return definitionbiz.ProjectTemplateImportPreview{SourceTemplateID: input.SourceTemplateID, Items: []configmodel.ProjectTemplateImportItem{}}, nil
}

func (s *projectTemplateImportTestStore) ImportProjectTemplate(_ context.Context, actor definitionbiz.Actor, target string, input definitionbiz.ProjectTemplateImportInput, hash string) (definitionbiz.ProjectTemplateDraft, error) {
	s.actor, s.target, s.input, s.hash = actor, target, input, hash
	s.calls++
	return definitionbiz.ProjectTemplateDraft{ProjectTemplateDraftSummary: configmodel.ProjectTemplateDraftSummary{DraftRevision: input.ExpectedDraftRevision + 1}}, nil
}

func TestProjectTemplateImportRoutes(t *testing.T) {
	const preview = "/open/v1/templates/target/draft:preview-template-import"
	const commit = "/open/v1/templates/target/draft:import-template"
	const base = `{"sourceTemplateId":"source","sourceTemplateRevision":2,"expectedDraftRevision":3`
	const selected = `,"selections":[{"kind":"module","id":"worklist"},{"kind":"automationTemplate","id":"notify"}]`
	const rename = `,"renames":[{"kind":"module","id":"worklist","targetName":"Delivery"}]`
	hash := strings.Repeat("a", 64)
	data := &projectTemplateImportTestStore{}
	server := signedInTestServer(t, data)
	for _, test := range []struct {
		path, body, contains string
		status               int
	}{
		{preview, base + `,"selections":[null]}`, "invalid_json", 400},
		{preview, base + `,"selections":[{"kind":"form","Id":"form"}]}`, "invalid_json", 400},
		{preview, base + `,"selections":[{"kind":"form","id":"form","id":"other"}]}`, "invalid_json", 400},
		{preview, base + `,"selections":[]}`, "invalid_project_template_import", 400},
		{preview, base + selected + `,"followSource":true}`, "invalid_json", 400},
		{preview, base + selected + `,"renames":[{"kind":"module","id":"worklist","targetName":"Delivery","targetKey":"new-key"}]}`, "invalid_json", 400},
		{preview, base + selected + `,"previewHash":"` + hash + `"}`, "invalid_json", 400},
		{commit, base + selected + `}`, "invalid_import_preview", 400},
		{commit, base + selected + `,"previewHash":"` + strings.Repeat("z", 64) + `"}`, "invalid_import_preview", 400},
		{preview, base + selected + rename + `}`, `"sourceTemplateId":"source"`, 200},
		{commit, base + selected + rename + `,"previewHash":"` + hash + `"}`, `"draftRevision":4`, 200},
	} {
		request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) {
			t.Fatalf("%s: got %d %s, want %d containing %q", test.path, response.Code, response.Body, test.status, test.contains)
		}
	}
	if data.calls != 2 || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.target != "target" ||
		data.input.SourceTemplateID != "source" || data.input.SourceTemplateRevision != 2 || data.input.ExpectedDraftRevision != 3 ||
		len(data.input.Selections) != 2 || data.input.Selections[0].Kind != "module" || data.input.Selections[1].Kind != "automationTemplate" ||
		len(data.input.Renames) != 1 || data.input.Renames[0].TargetName != "Delivery" || data.hash != hash {
		t.Fatalf("unexpected forwarded import command: %+v", data)
	}
}
