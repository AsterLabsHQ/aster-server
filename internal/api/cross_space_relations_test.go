package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type crossSpaceHTTPTestStore struct {
	Store
	deleted [3]string
	created store.CreateCrossSpaceRelationInput
}

func (s *crossSpaceHTTPTestStore) CreateCrossSpaceRelation(_ context.Context, _ store.Principal, _ string, input store.CreateCrossSpaceRelationInput) (store.CrossSpaceRelation, error) {
	s.created = input
	return store.CrossSpaceRelation{Source: input.Source, Target: input.Target}, nil
}

func (s *crossSpaceHTTPTestStore) DeleteCrossSpaceRecordLink(_ context.Context, _ store.Principal, projectID, recordID, linkID string) error {
	s.deleted = [3]string{projectID, recordID, linkID}
	return nil
}

func TestCrossSpaceRelationRequestValidation(t *testing.T) {
	server := testServer(t, &crossSpaceHTTPTestStore{}, true)
	const relation = "/open/v1/spaces/source-space/cross-space-relations"
	const record = "/open/v1/projects/project-a/records/" + httpTestRecordID
	cases := []struct {
		method string
		path   string
		body   string
		code   string
	}{
		{http.MethodPost, relation, `{"target":{"spaceID":"target-space"}}`, "invalid_json"},
		{http.MethodPost, relation, `{"target":{"spaceId":"target-space","workflowIds":null}}`, "invalid_json"},
		{http.MethodPost, relation, `{"target":{"spaceId":"target-space","projectId":"local","templateId":"template"}}`, "invalid_json"},
		{http.MethodPost, relation + "/relation-a:accept", `{"expectedRevision":-1}`, "invalid_revision"},
		{http.MethodPost, relation + "/relation-a:revoke", `{"expectedRevision":1,"id":"relation-a"}`, "invalid_json"},
		{http.MethodGet, record + "/cross-space-links?limit=101", "", "invalid_limit"},
		{http.MethodGet, record + "/cross-space-links?search=unsupported", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates", "", "invalid_relation_id"},
		{http.MethodGet, record + "/cross-space-link-candidates?relationId=a&relationId=b", "", "invalid_query"},
		{http.MethodPost, record + "/cross-space-links", `{"relationId":"x","projectId":"y"}`, "invalid_json"},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
}

func TestCreateCrossSpaceRelationProjectEndpoint(t *testing.T) {
	data := &crossSpaceHTTPTestStore{}
	server := testServer(t, data, true)
	request := httptest.NewRequest(http.MethodPost, "/open/v1/spaces/source-space/cross-space-relations", strings.NewReader(`{
		"name":"交付","reverseName":"来源",
		"source":{"spaceId":"source-space","projectId":"source-project","typeId":"asset"},
		"target":{"spaceId":"target-space","templateId":"target-template","typeId":"requirement"}}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || data.created.Source.ProjectID != "source-project" || data.created.Target.TemplateID != "target-template" ||
		!strings.Contains(response.Body.String(), `"projectId":"source-project"`) {
		t.Fatalf("project endpoint returned %d: %s", response.Code, response.Body)
	}
}

func TestDeleteCrossSpaceLinkReturnsExplicitNoContent(t *testing.T) {
	data := &crossSpaceHTTPTestStore{}
	server := testServer(t, data, true)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodDelete,
		"/open/v1/projects/project-a/records/"+httpTestRecordID+"/cross-space-links/link-a", nil))
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 || data.deleted != [3]string{"project-a", httpTestRecordID, "link-a"} {
		t.Fatalf("cross-space unlink returned %d %q, path=%v", response.Code, response.Body, data.deleted)
	}
}
