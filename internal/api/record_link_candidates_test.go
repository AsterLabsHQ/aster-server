package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitemapi "ones.local/backend/internal/api/workitem"
	domainworkitem "ones.local/backend/internal/domain/workitem"
)

type recordLinkCandidatesHTTPTestStore struct {
	applicationHTTPTestStore
	workitemapi.Service
	workItemActor domainworkitem.Actor
	input         domainworkitem.RecordLinkCandidateQuery
}

func (s *recordLinkCandidatesHTTPTestStore) ListRecordLinkCandidates(_ context.Context, actor domainworkitem.Actor, project, record string,
	input domainworkitem.RecordLinkCandidateQuery) (domainworkitem.RecordLinkCandidatePage, error) {
	s.workItemActor, s.project, s.record, s.input = actor, project, record, input
	return domainworkitem.RecordLinkCandidatePage{Items: []domainworkitem.RecordLinkCandidate{{ID: httpTestPeerRecordID, Title: "可关联工作项", RequiresAdjustment: input.Adjustable}},
		ConfigRevision: 1, SourceID: input.SourceID, FormID: "ticket-detail", AnchorRevision: testRelatedViewAnchorRevision, AdjustmentSearchAvailable: true}, nil
}

func TestRecordLinkCandidateRoute(t *testing.T) {
	data := &recordLinkCandidatesHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/link-candidates"
	for _, test := range []struct {
		query, contains string
		status          int
	}{
		{"?viewId=ordinary&sourceId=primary&search=bug+report&limit=2&cursor=opaque", `"formId":"ticket-detail","anchorRevision":"` + string(testRelatedViewAnchorRevision) + `"`, 200},
		{"?search=bug", "invalid_record_link_candidate_query", 400},
		{"?viewId=ordinary&relationId=supplied", "invalid_query", 400},
		{"?viewId=ordinary&search=a&search=b", "invalid_query", 400},
		{"?viewId=ordinary&sourceId=primary&limit=101", "invalid_limit", 400},
		{"?viewId=ordinary&sourceId=primary&adjustable=true&search=+", "invalid_search", 400},
		{"?viewId=ordinary&sourceId=primary&adjustable=1", "invalid_query", 400},
		{"?viewId=ordinary&sourceId=primary&adjustable=false&adjustable=true", "invalid_query", 400},
	} {
		request := httptest.NewRequest(http.MethodGet, path+test.query, nil)
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s got %d: %s", test.query, response.Code, response.Body)
		}
	}
	if data.workItemActor.InstallationID() != "installation" || data.project != "project" || data.record != httpTestRecordID ||
		data.input != (domainworkitem.RecordLinkCandidateQuery{ViewID: "ordinary", SourceID: "primary", Search: "bug report", Limit: 2, Cursor: "opaque"}) {
		t.Fatalf("link candidate route lost scoped inputs: %+v", data)
	}
	request := httptest.NewRequest(http.MethodGet, path+"?viewId=ordinary&sourceId=primary&search=bug&adjustable=true", nil)
	request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !data.input.Adjustable || data.input.Search != "bug" ||
		!strings.Contains(response.Body.String(), `"requiresAdjustment":true`) ||
		!strings.Contains(response.Body.String(), `"adjustmentSearchAvailable":true`) {
		t.Fatalf("adjustable candidates returned %d %s, query=%+v", response.Code, response.Body, data.input)
	}
}
