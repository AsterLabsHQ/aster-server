package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type recordLinkCandidatesHTTPTestStore struct {
	applicationHTTPTestStore
	input store.RecordLinkCandidateQuery
}

func (s *recordLinkCandidatesHTTPTestStore) ListRecordLinkCandidates(_ context.Context, actor store.Principal, project, record string,
	input store.RecordLinkCandidateQuery) (store.RecordLinkCandidatePage, error) {
	s.actor, s.project, s.record, s.input = actor, project, record, input
	return store.RecordLinkCandidatePage{Items: []store.RecordLinkCandidate{{ID: httpTestPeerRecordID, Title: "可关联工作项"}},
		ConfigRevision: 1, SourceID: input.SourceID, FormID: "ticket-detail", AnchorRevision: 3}, nil
}

func TestRecordLinkCandidateRoute(t *testing.T) {
	data := &recordLinkCandidatesHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/link-candidates"
	for _, test := range []struct {
		query, contains string
		status          int
	}{
		{"?viewId=ordinary&sourceId=primary&search=bug+report&limit=2&cursor=opaque", `"formId":"ticket-detail","anchorRevision":3`, 200},
		{"?search=bug", "invalid_record_link_candidate_query", 400},
		{"?viewId=ordinary&relationId=supplied", "invalid_query", 400},
		{"?viewId=ordinary&search=a&search=b", "invalid_query", 400},
		{"?viewId=ordinary&sourceId=primary&limit=101", "invalid_limit", 400},
	} {
		request := httptest.NewRequest(http.MethodGet, path+test.query, nil)
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.contains) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s got %d: %s", test.query, response.Code, response.Body)
		}
	}
	if data.actor.InstallationID != "installation" || data.project != "project" || data.record != httpTestRecordID ||
		data.input != (store.RecordLinkCandidateQuery{ViewID: "ordinary", SourceID: "primary", Search: "bug report", Limit: 2, Cursor: "opaque"}) {
		t.Fatalf("link candidate route lost scoped inputs: %+v", data)
	}
}
