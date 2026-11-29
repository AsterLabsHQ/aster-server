package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type recordRelatedViewHTTPTestStore struct {
	applicationHTTPTestStore
	view  string
	query store.RecordPageQuery
}

func (s *recordRelatedViewHTTPTestStore) ReadRecordRelatedView(_ context.Context, actor store.Principal, project, record, view string,
	input store.RecordPageQuery) (store.RecordRelatedViewPage, error) {
	s.actor, s.project, s.record, s.view, s.query = actor, project, record, view, input
	return store.RecordRelatedViewPage{Items: []store.RecordRelatedViewItem{}, Columns: []store.RecordRelatedViewColumn{
		{ID: "title", Kind: "title", Name: "工作项名称"},
	}, FormID: "details", AnchorRevision: 4, ConfigRevision: 2}, nil
}

func TestRecordRelatedViewReadRoute(t *testing.T) {
	data := &recordRelatedViewHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/related-views/overview"
	for _, test := range []struct {
		query, body string
		status      int
	}{
		{"?limit=3&cursor=opaque", `"formId":"details","anchorRevision":4,"configRevision":2`, 200},
		{"?limit=101", "invalid_limit", 400},
		{"?limit=3&limit=4", "invalid_query", 400},
		{"?sourceId=outside", "invalid_query", 400},
	} {
		request := httptest.NewRequest(http.MethodGet, path+test.query, nil)
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.body) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s got %d: %s", test.query, response.Code, response.Body)
		}
	}
	if data.actor.InstallationID != "installation" || data.project != "project" || data.record != httpTestRecordID ||
		data.view != "overview" || data.query != (store.RecordPageQuery{Limit: 3, Cursor: "opaque"}) {
		t.Fatalf("detail related view lost scoped inputs: %+v", data)
	}
}
