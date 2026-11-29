package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type adoptedSpaceTestStore struct {
	Store
	actor    store.Principal
	space    string
	project  string
	revision int64
	version  int64
	created  store.CreateProjectInput
	item     store.CreateRecordInput
	changed  store.UpdateRecordInput
}

func (s *adoptedSpaceTestStore) CreateProject(_ context.Context, actor store.Principal, input store.CreateProjectInput) (store.Project, error) {
	s.actor, s.created = actor, input
	return store.Project{ID: "new-project", Name: input.Name, SpaceID: input.SpaceID}, nil
}

func (s *adoptedSpaceTestStore) PreviewProjectSpaceRelease(_ context.Context, actor store.Principal, project string, revision int64) (store.ProjectSpaceReleasePreview, error) {
	s.actor, s.project, s.version = actor, project, revision
	return store.ProjectSpaceReleasePreview{}, nil
}

func (s *adoptedSpaceTestStore) AdoptProjectSpaceRelease(_ context.Context, actor store.Principal, project string, expectedRevision, revision int64) (store.ProjectConfig, error) {
	s.actor, s.project, s.revision, s.version = actor, project, expectedRevision, revision
	return store.ProjectConfig{Revision: expectedRevision + 1, SpaceReleaseRevision: revision}, nil
}

func (s *adoptedSpaceTestStore) ImportProjectSpaceDraft(_ context.Context, actor store.Principal, space, project string, revision int64) (store.SpaceConfiguration, error) {
	s.actor, s.space, s.project, s.revision = actor, space, project, revision
	return store.SpaceConfiguration{Revision: revision + 1}, nil
}

func (s *adoptedSpaceTestStore) CreateRecord(_ context.Context, actor store.Principal, project string, input store.CreateRecordInput, _ string) (store.Record, error) {
	s.actor, s.project, s.item = actor, project, input
	return store.Record{ID: "item", WorkflowID: input.WorkflowID}, nil
}

func (s *adoptedSpaceTestStore) UpdateRecord(_ context.Context, actor store.Principal, project, itemID string, input store.UpdateRecordInput) (store.Record, error) {
	s.actor, s.project, s.changed = actor, project, input
	return store.Record{ID: itemID, Revision: input.Revision + 1}, nil
}

func TestAdoptionAndLegacyImportCommandInputs(t *testing.T) {
	data := &adoptedSpaceTestStore{}
	server := signedInTestServer(t, data)
	const projects = "/open/v1/projects"
	const config = projects + "/project/configuration"
	const importDraft = "/open/v1/spaces/space/configuration/draft:import-project"
	for _, tc := range []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{http.MethodPost, projects, `{"name":"A","spaceReleaseRevision":2}`, 400, "invalid_space_release_source"},
		{http.MethodPost, projects, `{"name":"A","spaceId":"space","spaceReleaseRevision":2,"templateId":"software"}`, 400, "invalid_space_release_source"},
		{http.MethodPost, projects, `{"name":"A","spaceId":"space","spaceReleaseRevision":2}`, 201, `"spaceId":"space"`},
		{http.MethodGet, config + "/space-releases/zero/preview", "", 400, "invalid_revision"},
		{http.MethodGet, config + "/space-releases/3/preview", "", 200, ""},
		{http.MethodPost, config + ":adopt-space-release", `{"releaseRevision":3,"expectedRevision":1}`, 200, `"spaceReleaseRevision":3`},
		{http.MethodPost, importDraft, `{"projectId":"project","expectedDraftRevision":0}`, 400, "invalid_revision"},
		{http.MethodPost, importDraft, `{"projectId":"project","expectedDraftRevision":5}`, 200, `"revision":6`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
			t.Fatalf("%s %s got %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.created.SpaceReleaseRevision != 2 ||
		data.version != 3 || data.project != "project" || data.space != "space" || data.revision != 5 {
		t.Fatalf("commands lost inputs: %+v", data)
	}
}

func TestWorkItemFlowCommandInputs(t *testing.T) {
	data := &adoptedSpaceTestStore{}
	server := signedInTestServer(t, data)
	const records = "/open/v1/projects/project/records"
	for _, tc := range []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{http.MethodPost, records, `{"typeId":"bug","title":"Defect","workflowId":"a/b"}`, 400, "invalid_identifier"},
		{http.MethodPost, records, `{"typeId":"bug","title":"Defect","workflowId":"urgent","roleAssignments":{"qa":null}}`, 400, "invalid_role_assignments"},
		{http.MethodPost, records, `{"typeId":"bug","title":"Defect","workflowId":"urgent","roleAssignments":{"qa":["qa-member"]}}`, 201, `"workflowId":"urgent"`},
		{http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":1,"status":"done","transitionValues":{"bad/id":"value"}}`, 400, "invalid_identifier"},
		{http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":1,"status":"done","transitionValues":{"note":"verified"}}`, 200, `"revision":2`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
			t.Fatalf("%s %s got %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
	if data.item.WorkflowID != "urgent" || len(data.item.RoleAssignments["qa"]) != 1 ||
		string(data.changed.TransitionValues["note"]) != `"verified"` || data.actor.MemberID != "member" {
		t.Fatalf("workflow inputs lost: %+v", data)
	}
}
