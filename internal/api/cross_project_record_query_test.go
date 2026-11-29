package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type crossProjectRecordQueryTestStore struct {
	Store
	actor store.Principal
	input store.CrossProjectRecordQueryInput
}

func (s *crossProjectRecordQueryTestStore) QueryRecordsAcrossProjects(_ context.Context, actor store.Principal, input store.CrossProjectRecordQueryInput) (store.CrossProjectRecordQueryPage, error) {
	s.actor, s.input = actor, input
	return store.CrossProjectRecordQueryPage{Items: []store.CrossProjectRecordQueryItem{}, ProjectRevisions: []store.CrossRecordProjectRevision{}}, nil
}

func TestCrossProjectRecordQueryTransport(t *testing.T) {
	for _, example := range []struct {
		name, body string
		status     int
	}{
		{"valid", `{"projects":[{"projectId":"project-one","query":{"typeIds":["issue"],"fieldIds":[],"filter":{"fieldId":"effort","operator":"gte","value":9007199254740993}}},{"projectId":"project-two"}],"limit":2,"cursor":"opaque"}`, http.StatusOK},
		{"missing scope", `{}`, http.StatusBadRequest},
		{"empty scope", `{"projects":[]}`, http.StatusBadRequest},
		{"missing project ID", `{"projects":[{"query":{}}]}`, http.StatusBadRequest},
		{"null criteria", `{"projects":[{"projectId":"project-one","query":null}]}`, http.StatusBadRequest},
		{"local sorting", `{"projects":[{"projectId":"project-one","query":{"sort":"title_asc"}}]}`, http.StatusBadRequest},
		{"local paging", `{"projects":[{"projectId":"project-one","query":{"limit":2}}]}`, http.StatusBadRequest},
		{"duplicated nested property", `{"projects":[{"projectId":"project-one","query":{"fieldIds":[],"fieldIds":["other"]}}]}`, http.StatusBadRequest},
	} {
		t.Run(example.name, func(t *testing.T) {
			data := &crossProjectRecordQueryTestStore{}
			server := signedInTestServer(t, data)
			request := httptest.NewRequest(http.MethodPost, "/open/v1/records:query", strings.NewReader(example.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != example.status || (len(data.input.Projects) != 0) != (example.status == http.StatusOK) {
				t.Fatalf("unexpected transport result: %d %s", response.Code, response.Body)
			}
			if example.status == http.StatusOK {
				first := data.input.Projects[0]
				if data.actor.MemberID != "member" || data.input.Limit != 2 || data.input.Cursor != "opaque" ||
					first.ProjectID != "project-one" || first.Query.FieldIDs == nil || len(*first.Query.FieldIDs) != 0 ||
					first.Query.Filter == nil || string(first.Query.Filter.Value) != "9007199254740993" ||
					data.input.Projects[1].ProjectID != "project-two" {
					t.Fatalf("scope, identity or filter lost in transport: %+v %+v", data.actor, data.input)
				}
			}
		})
	}
}
