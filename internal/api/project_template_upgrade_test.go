package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type templateUpgradeTestStore struct {
	Store
	actor   store.Principal
	project string
	input   store.ProjectTemplateUpgradeInput
	hash    string
	calls   int
}

func (s *templateUpgradeTestStore) PreviewProjectTemplateUpgrade(_ context.Context, actor store.Principal, project string, input store.ProjectTemplateUpgradeInput) (store.ProjectTemplateUpgradePreview, error) {
	s.actor, s.project, s.input = actor, project, input
	s.calls++
	return store.ProjectTemplateUpgradePreview{ProjectRevision: input.ExpectedRevision, TemplateID: "scoped-template"}, nil
}

func (s *templateUpgradeTestStore) ApplyProjectTemplateUpgrade(_ context.Context, actor store.Principal, project string, input store.ProjectTemplateUpgradeInput, hash string) (store.ProjectConfig, error) {
	s.actor, s.project, s.input, s.hash = actor, project, input, hash
	s.calls++
	return store.ProjectConfig{Revision: input.ExpectedRevision + 1}, nil
}

func TestProjectTemplateUpgradeRoutes(t *testing.T) {
	const endpoint = "/open/v1/projects/original/configuration/template-upgrades:"
	const input = `"templateRevision":2,"expectedRevision":5,"sections":["modules"]`
	const resolutions = `,"resolutions":[{"section":"modules","id":"entry","choice":"local"}]`
	hash := strings.Repeat("a", 64)
	data := &templateUpgradeTestStore{}
	server := signedInTestServer(t, data)
	for _, row := range []struct {
		action, body, contains string
		status                 int
	}{
		{"preview", `{` + input + `,"resolutions":[null]}`, "invalid_json", 400},
		{"preview", `{` + input + `,"resolutions":[{"section":"modules","id":"entry","Choice":"local"}]}`, "invalid_json", 400},
		{"preview", `{` + input + `,"previewHash":"` + hash + `"}`, "invalid_json", 400},
		{"preview", `{"templateRevision":0,"expectedRevision":5,"sections":["modules"]}`, "invalid_revision", 400},
		{"preview", `{` + input + resolutions + `}`, `"templateId":"scoped-template"`, 200},
		{"apply", `{` + input + resolutions + `,"previewHash":"` + hash + `"}`, `"revision":6`, 200},
	} {
		request := httptest.NewRequest(http.MethodPost, endpoint+row.action, strings.NewReader(row.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != row.status || !strings.Contains(response.Body.String(), row.contains) {
			t.Fatalf("%s: got %d %q, want %d containing %q", row.action, response.Code, response.Body, row.status, row.contains)
		}
	}
	if data.calls != 2 || data.project != "original" || data.actor.TenantID != "tenant" || data.actor.MemberID != "member" ||
		data.hash != hash || data.input.ExpectedRevision != 5 || data.input.TemplateRevision != 2 ||
		len(data.input.Sections) != 1 || data.input.Sections[0] != "modules" || len(data.input.Resolutions) != 1 ||
		data.input.Resolutions[0] != (store.ProjectTemplateUpgradeResolution{Section: "modules", ID: "entry", Choice: "local"}) {
		t.Fatalf("unexpected forwarded upgrade command: %+v", data)
	}
}
