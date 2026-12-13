package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

type templateUpgradeTestStore struct {
	definitionTestService
	actor      definitionbiz.Actor
	templateID string
	preview    configmodel.ProjectTemplateUpgradeInput
	apply      configmodel.ApplyProjectTemplateUpgradeInput
	calls      int
}

func (s *templateUpgradeTestStore) TemplateUpgradeProjects(_ context.Context, actor definitionbiz.Actor, templateID string) ([]definitionbiz.ProjectTemplateUpgradeProject, error) {
	s.actor, s.templateID = actor, templateID
	s.calls++
	return nil, nil
}

func (s *templateUpgradeTestStore) PreviewTemplateUpgrade(_ context.Context, actor definitionbiz.Actor, templateID string, input definitionbiz.ProjectTemplateUpgradeInput) (definitionbiz.ProjectTemplateUpgradeResult, error) {
	s.actor, s.templateID, s.preview = actor, templateID, input
	s.calls++
	return definitionbiz.ProjectTemplateUpgradeResult{
		TemplateID: templateID, TemplateRevision: input.TemplateRevision, PreviewHash: strings.Repeat("a", 64),
		Projects: []configmodel.ProjectTemplateUpgradeEntry{{ProjectID: input.Projects[0].ProjectID, Status: "conflicts"}},
	}, nil
}

func (s *templateUpgradeTestStore) ApplyTemplateUpgrade(_ context.Context, actor definitionbiz.Actor, templateID string, input definitionbiz.ApplyProjectTemplateUpgradeInput) (definitionbiz.ProjectTemplateUpgradeResult, error) {
	s.actor, s.templateID, s.apply = actor, templateID, input
	s.calls++
	return definitionbiz.ProjectTemplateUpgradeResult{
		TemplateID: templateID, TemplateRevision: input.TemplateRevision,
		Projects: []configmodel.ProjectTemplateUpgradeEntry{{ProjectID: input.Projects[0].ProjectID, Status: "drafted"}},
	}, nil
}

func TestProjectTemplateUpgradeTransport(t *testing.T) {
	const path = "/open/v1/templates/template/upgrade-projects"
	const selectProject = `{"templateRevision":2,"projects":[{"projectId":"project","resolutions":{"/workflows/release/nodes/approve":"template"}}]`
	hash := strings.Repeat("a", 64)
	data := &templateUpgradeTestStore{}
	server := signedInTestServer(t, data)
	for _, scenario := range []struct {
		name, method, url, body, contains string
		wantStatus                        int
	}{
		{"empty list", http.MethodGet, path, "", `"items":[]`, 200},
		{"preview", http.MethodPost, path + ":preview", selectProject + "}", `"status":"conflicts"`, 200},
		{"apply", http.MethodPost, path + ":apply", selectProject + `,"previewHash":"` + hash + `","publishConflictFree":true}`, `"status":"drafted"`, 200},
		{"apply-only key on preview", http.MethodPost, path + ":preview", selectProject + `,"publishConflictFree":true}`, "invalid_json", 400},
		{"duplicate top-level key", http.MethodPost, path + ":preview", selectProject + `,"templateRevision":3}`, "invalid_json", 400},
		{"duplicate change key", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"projectId":"project","resolutions":{"node":"project","node":"template"}}]}`, "invalid_json", 400},
		{"duplicate project", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"projectId":"project"},{"projectId":"project","resolutions":{"node":"template"}}]}`, "invalid_template_upgrade_projects", 400},
		{"null selection", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[null]}`, "invalid_json", 400},
		{"null resolutions", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"projectId":"project","resolutions":null}]}`, "invalid_json", 400},
		{"wrong selection key casing", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"ProjectId":"project"}]}`, "invalid_json", 400},
		{"invalid choice", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"projectId":"project","resolutions":{"node":"anything"}}]}`, "invalid_json", 400},
		{"invalid change id", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"projectId":"project","resolutions":{"":"template"}}]}`, "invalid_json", 400},
		{"invalid project id", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[{"projectId":"with spaces"}]}`, "invalid_identifier", 400},
		{"missing hash", http.MethodPost, path + ":apply", selectProject + "}", "invalid_template_upgrade_preview", 400},
		{"invalid hash", http.MethodPost, path + ":apply", selectProject + `,"previewHash":"` + strings.Repeat("z", 64) + `"}`, "invalid_template_upgrade_preview", 400},
		{"noncanonical hash", http.MethodPost, path + ":apply", selectProject + `,"previewHash":"` + strings.ToUpper(hash) + `"}`, "invalid_template_upgrade_preview", 400},
		{"negative revision", http.MethodPost, path + ":preview", `{"templateRevision":-1,"projects":[{"projectId":"project"}]}`, "invalid_revision", 400},
		{"empty selection", http.MethodPost, path + ":preview", `{"templateRevision":2,"projects":[]}`, "invalid_template_upgrade_projects", 400},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			request := httptest.NewRequest(scenario.method, scenario.url, strings.NewReader(scenario.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != scenario.wantStatus || !strings.Contains(response.Body.String(), scenario.contains) {
				t.Fatalf("got %d %s, want %d containing %q", response.Code, response.Body, scenario.wantStatus, scenario.contains)
			}
		})
	}
	if data.calls != 3 || data.templateID != "template" || data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" ||
		data.preview.TemplateRevision != 2 || data.preview.Projects[0].ProjectID != "project" ||
		data.preview.Projects[0].Resolutions["/workflows/release/nodes/approve"] != "template" ||
		!data.apply.PublishConflictFree || data.apply.PreviewHash != hash {
		t.Fatalf("unexpected forwarded upgrade request: %+v", data)
	}
}

func TestProjectTemplateUpgradeProjectLimit(t *testing.T) {
	data := &templateUpgradeTestStore{}
	server := signedInTestServer(t, data)
	projects := make([]string, configmodel.MaxProjectTemplateUpgradeProjects+1)
	for i := range projects {
		projects[i] = fmt.Sprintf(`{"projectId":"project-%d"}`, i)
	}
	body := `{"templateRevision":2,"projects":[` + strings.Join(projects, ",") + `]}`
	request := httptest.NewRequest(http.MethodPost, "/open/v1/templates/template/upgrade-projects:preview", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != 400 || !strings.Contains(response.Body.String(), "invalid_template_upgrade_projects") || data.calls != 0 {
		t.Fatalf("oversized selection got %d %s and %d store calls", response.Code, response.Body, data.calls)
	}
}

func TestProjectTemplateUpgradeLatestRelease(t *testing.T) {
	data := &templateUpgradeTestStore{}
	server := signedInTestServer(t, data)
	request := httptest.NewRequest(http.MethodPost, "/open/v1/templates/template/upgrade-projects:preview",
		strings.NewReader(`{"projects":[{"projectId":"project"}]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.calls != 1 || data.preview.TemplateRevision != 0 {
		t.Fatalf("implicit latest release got %d %s and store input %+v", response.Code, response.Body, data.preview)
	}
}
