package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/kernel/authz"
)

type crossSpaceHTTPTestStore struct {
	crossSpaceTestService
	deleted    [3]string
	created    crossspacecontract.CreateCrossSpaceRelationInput
	query      crossspacecontract.CrossSpaceLinkQueryInput
	candidates crossspacecontract.CrossSpaceCandidateQueryInput
	link       crossspacecontract.CreateCrossSpaceRecordLinkInput
}

func (s *crossSpaceHTTPTestStore) CreateCrossSpaceRelation(_ context.Context, _ authz.Subject, _ string, _ string, input crossspacecontract.CreateCrossSpaceRelationInput) (crossspacecontract.CrossSpaceRelation, error) {
	s.created = input
	return crossspacecontract.CrossSpaceRelation{Source: input.Source, Target: input.Target}, nil
}

func (s *crossSpaceHTTPTestStore) DeleteCrossSpaceRecordLink(_ context.Context, _ authz.Subject, _ string, projectID, recordID, linkID string) error {
	s.deleted = [3]string{projectID, recordID, linkID}
	return nil
}

func (s *crossSpaceHTTPTestStore) ListCrossSpaceRecordLinks(_ context.Context, _ authz.Subject, _ string, _, _ string, input crossspacecontract.CrossSpaceLinkQueryInput) (crossspacecontract.CrossSpaceLinkPage, error) {
	s.query = input
	return crossspacecontract.CrossSpaceLinkPage{Items: []crossspacecontract.CrossSpaceRecordLink{}, Relations: []crossspacecontract.CrossSpaceRelation{},
		ConfigRevision: 3, SourceID: input.SourceID, ViewColumns: []crossspacecontract.RecordLinkViewColumn{{Kind: "title"}, {Kind: "project"}}}, nil
}

func (s *crossSpaceHTTPTestStore) ListCrossSpaceLinkCandidates(_ context.Context, _ authz.Subject, _ string, _, _ string, input crossspacecontract.CrossSpaceCandidateQueryInput) (crossspacecontract.CrossSpaceCandidatePage, error) {
	s.candidates = input
	items := []crossspacecontract.CrossSpaceRecordEndpoint{}
	if input.Adjustable {
		items = append(items, crossspacecontract.CrossSpaceRecordEndpoint{
			RecordLinkEndpoint: crossspacecontract.RecordLinkEndpoint{ID: httpTestPeerRecordID},
			RequiresAdjustment: true,
		})
	}
	return crossspacecontract.CrossSpaceCandidatePage{Items: items, AdjustmentSearchAvailable: input.Adjustable, ViewGuard: &crossspacecontract.CrossSpaceRelatedViewGuard{ViewID: input.ViewID, SourceID: input.SourceID,
		Snapshot: strings.Repeat("A", 43), ExpectedConfigRevision: 3, ExpectedCrossSpaceFieldBindingsRevision: 2, ExpectedRelationRevision: 1}}, nil
}

func (s *crossSpaceHTTPTestStore) CreateCrossSpaceRecordLink(_ context.Context, _ authz.Subject, _ string, _, _ string, input crossspacecontract.CreateCrossSpaceRecordLinkInput) (crossspacecontract.CrossSpaceRecordLink, error) {
	s.link = input
	return crossspacecontract.CrossSpaceRecordLink{ID: "link-from-view"}, nil
}

func TestCrossSpaceRelationRequestValidation(t *testing.T) {
	server := signedInTestServer(t, &crossSpaceHTTPTestStore{})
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
		{http.MethodGet, record + "/cross-space-links?adjustable=true", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-links?viewId=", "", "invalid_view_id"},
		{http.MethodGet, record + "/cross-space-links?viewId=summary", "", "invalid_view_id"},
		{http.MethodGet, record + "/cross-space-links?sourceId=primary", "", "invalid_view_id"},
		{http.MethodGet, record + "/cross-space-links?viewId=one&viewId=two", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-links?viewId=one&relationId=two", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates", "", "invalid_relation_id"},
		{http.MethodGet, record + "/cross-space-link-candidates?viewId=", "", "invalid_view_id"},
		{http.MethodGet, record + "/cross-space-link-candidates?viewId=summary", "", "invalid_view_id"},
		{http.MethodGet, record + "/cross-space-link-candidates?relationId=direct&sourceId=primary", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates?viewId=one&relationId=two", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates?viewId=one&viewId=two", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates?relationId=a&relationId=b", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates?relationId=direct&search=a&adjustable=true", "", "invalid_query"},
		{http.MethodGet, record + "/cross-space-link-candidates?viewId=one&sourceId=primary&adjustable=true", "", "invalid_search"},
		{http.MethodGet, record + "/cross-space-link-candidates?viewId=one&sourceId=primary&search=a&adjustable=", "", "invalid_query"},
		{http.MethodPost, record + "/cross-space-links", `{"relationId":"x","projectId":"y"}`, "invalid_json"},
		{http.MethodPost, record + "/cross-space-links", `{"relationId":"x","view":{}}`, "invalid_json"},
		{http.MethodPost, record + "/cross-space-links", `{"view":{"viewId":"x"}}`, "invalid_json"},
		{http.MethodPost, record + "/cross-space-links", `{"view":{"viewId":"x","sourceId":"primary","snapshot":"bad","expectedConfigRevision":3,"expectedCrossSpaceFieldBindingsRevision":2,"expectedRelationRevision":1}}`, "invalid_cross_space_view_guard"},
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

func TestCrossSpaceRelatedViewAttachTransport(t *testing.T) {
	data := &crossSpaceHTTPTestStore{}
	server := signedInTestServer(t, data)
	const base = "/open/v1/projects/project-a/records/" + httpTestRecordID
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		base+"/cross-space-link-candidates?viewId=project-summary&sourceId=primary&limit=3&cursor=next&search=case", nil))
	if response.Code != http.StatusOK || data.candidates != (crossspacecontract.CrossSpaceCandidateQueryInput{ViewID: "project-summary", SourceID: "primary", Limit: 3, Cursor: "next", Search: "case"}) ||
		!strings.Contains(response.Body.String(), `"viewGuard":{"viewId":"project-summary","sourceId":"primary","snapshot":"`) {
		t.Fatalf("configured candidates returned %d %s, query=%+v", response.Code, response.Body, data.candidates)
	}
	response = httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		base+"/cross-space-link-candidates?viewId=project-summary&sourceId=primary&search=case&adjustable=true", nil))
	if response.Code != http.StatusOK || !data.candidates.Adjustable || data.candidates.Search != "case" ||
		!strings.Contains(response.Body.String(), `"requiresAdjustment":true`) ||
		!strings.Contains(response.Body.String(), `"adjustmentSearchAvailable":true`) {
		t.Fatalf("adjustable cross-space candidates returned %d %s, query=%+v", response.Code, response.Body, data.candidates)
	}
	response = httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, base+"/cross-space-links", strings.NewReader(`{
		"targetProjectId":"peer-project","targetRecordId":"`+httpTestRecordID+`",
		"view":{"viewId":"project-summary","sourceId":"primary","snapshot":"`+strings.Repeat("A", 43)+`",
		"expectedConfigRevision":3,"expectedCrossSpaceFieldBindingsRevision":2,"expectedRelationRevision":1}}`))
	request.Header.Set("Content-Type", "application/json")
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || data.link.View == nil || data.link.View.ViewID != "project-summary" || data.link.View.SourceID != "primary" ||
		data.link.RelationID != "" || data.link.Field != nil || data.link.TargetProjectID != "peer-project" {
		t.Fatalf("guarded attach returned %d %s, command=%+v", response.Code, response.Body, data.link)
	}
}

func TestCrossSpaceRelatedViewTransport(t *testing.T) {
	data := &crossSpaceHTTPTestStore{}
	server := signedInTestServer(t, data)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		"/open/v1/projects/project-a/records/"+httpTestRecordID+"/cross-space-links?viewId=project-summary&sourceId=primary&limit=3&cursor=next", nil))
	if response.Code != http.StatusOK || data.query.ViewID != "project-summary" || data.query.SourceID != "primary" || data.query.Limit != 3 || data.query.Cursor != "next" ||
		!strings.Contains(response.Body.String(), `"viewColumns":[{"kind":"title"},{"kind":"project"}]`) ||
		!strings.Contains(response.Body.String(), `"configRevision":3`) || !strings.Contains(response.Body.String(), `"sourceId":"primary"`) {
		t.Fatalf("cross-space configured view returned %d %s, query=%+v", response.Code, response.Body, data.query)
	}
}

func TestCreateCrossSpaceRelationProjectEndpoint(t *testing.T) {
	data := &crossSpaceHTTPTestStore{}
	server := signedInTestServer(t, data)
	request := httptest.NewRequest(http.MethodPost, "/open/v1/spaces/source-space/cross-space-relations", strings.NewReader(`{
		"name":"交付","reverseName":"来源",
		"source":{"spaceId":"source-space","projectId":"source-project","typeId":"asset"},
		"target":{"spaceId":"target-space","projectId":"target-project","typeId":"requirement"}}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || data.created.Source.ProjectID != "source-project" || data.created.Target.ProjectID != "target-project" ||
		!strings.Contains(response.Body.String(), `"projectId":"source-project"`) {
		t.Fatalf("project endpoint returned %d: %s", response.Code, response.Body)
	}
}

func TestDeleteCrossSpaceLinkReturnsExplicitNoContent(t *testing.T) {
	data := &crossSpaceHTTPTestStore{}
	server := signedInTestServer(t, data)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodDelete,
		"/open/v1/projects/project-a/records/"+httpTestRecordID+"/cross-space-links/link-a", nil))
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 || data.deleted != [3]string{"project-a", httpTestRecordID, "link-a"} {
		t.Fatalf("cross-space unlink returned %d %q, path=%v", response.Code, response.Body, data.deleted)
	}
}
