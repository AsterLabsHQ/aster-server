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
	ops   *store.RecordRelatedViewQuery
}

func (s *recordRelatedViewHTTPTestStore) ReadRecordRelatedView(_ context.Context, actor store.Principal, project, record, view string,
	input store.RecordPageQuery) (store.RecordRelatedViewPage, error) {
	s.actor, s.project, s.record, s.view, s.query = actor, project, record, view, input
	columns := []store.RecordRelatedViewColumn{{ID: "title", Kind: "title", Name: "工作项名称"}}
	return store.RecordRelatedViewPage{Items: []store.RecordRelatedViewItem{}, Columns: columns,
		FormID: "details", AnchorRevision: 4, ConfigRevision: 2}, nil
}

func (s *recordRelatedViewHTTPTestStore) QueryRecordRelatedView(_ context.Context, actor store.Principal, project, record, view string,
	input store.RecordRelatedViewQuery) (store.RecordRelatedViewPage, error) {
	s.actor, s.project, s.record, s.view, s.ops = actor, project, record, view, &input
	return store.RecordRelatedViewPage{Items: []store.RecordRelatedViewItem{}, Columns: []store.RecordRelatedViewColumn{},
		OperationColumns: []store.RecordRelatedViewColumn{{ID: "priority", Kind: "field", Name: "优先级", Position: 1, FieldKind: "number"}},
		FormID:           "details", AnchorRevision: 4, ConfigRevision: 2}, nil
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
		if test.status == 200 && strings.Contains(response.Body.String(), `"operationColumns"`) {
			t.Fatalf("normal related view GET included optional query metadata: %s", response.Body)
		}
	}
	if data.actor.InstallationID != "installation" || data.project != "project" || data.record != httpTestRecordID ||
		data.view != "overview" || data.query != (store.RecordPageQuery{Limit: 3, Cursor: "opaque"}) {
		t.Fatalf("detail related view lost scoped inputs: %+v", data)
	}
}

func TestRecordRelatedViewQueryRoute(t *testing.T) {
	data := &recordRelatedViewHTTPTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/related-views/overview:query"
	for _, test := range []struct {
		query, body, want string
		status            int
	}{
		{"?limit=2", `{}`, "invalid_query", 400},
		{"", `{"limit":0}`, "invalid_json", 400},
		{"", `{"cursor":1}`, "invalid_json", 400},
		{"", `{"sortDirection":"desc"}`, "invalid_json", 400},
		{"", `{"sortColumnId":"priority","sortDirection":"other"}`, "invalid_json", 400},
		{"", `{"groupColumnId":"*"}`, "invalid_json", 400},
		{"", `{"groupColumnId":"priority","groupColumnId":"status"}`, "invalid_json", 400},
		{"", `{"groupColumnId":null}`, "invalid_json", 400},
		{"", `{"filter":{"any":[]}}`, "invalid_json", 400},
		{"", `{"filter":{"fieldKey":"priority","operator":"eq","value":5}}`, "invalid_json", 400},
		{"", `{"sourceId":"outside"}`, "invalid_json", 400},
		{"", `{"limit":3,"cursor":"query-page","sortColumnId":"priority","sortDirection":"desc","groupColumnId":"status",` +
			`"filter":{"all":[{"fieldId":"priority","operator":"gt","value":9007199254740993}]}}`, `"operationColumns":[{"id":"priority"`, 200},
	} {
		request := httptest.NewRequest(http.MethodPost, path+test.query, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.want) || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s got %d: %s", test.query, test.body, response.Code, response.Body)
		}
		if test.status != 200 && data.ops != nil {
			t.Fatalf("invalid query reached the store: %+v", data.ops)
		}
	}
	if data.actor.InstallationID != "installation" || data.project != "project" || data.record != httpTestRecordID || data.view != "overview" ||
		data.ops == nil || data.ops.Limit != 3 || data.ops.Cursor != "query-page" || data.ops.SortColumnID != "priority" ||
		data.ops.SortDirection != "desc" || data.ops.GroupColumnID != "status" || data.ops.Filter == nil || len(data.ops.Filter.All) != 1 ||
		string(data.ops.Filter.All[0].Value) != "9007199254740993" {
		t.Fatalf("related view query lost authenticated or exact numeric arguments: %+v", data)
	}
}
