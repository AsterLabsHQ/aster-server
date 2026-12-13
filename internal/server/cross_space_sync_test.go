package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

type crossSpaceSyncHTTPTestStore struct {
	crossSpaceTestService
	path  [3]string
	grant crossspacemodel.CrossSpaceSyncGrantInput
	rule  crossspacemodel.CrossSpaceSyncRuleInput
	page  crossspacemodel.ReceiptPageQuery
}

func (s *crossSpaceSyncHTTPTestStore) ListCrossSpaceSync(_ context.Context, _ authz.Subject, _ string, spaceID, relationID string) ([]crossspacemodel.CrossSpaceSyncDirection, error) {
	s.path = [3]string{spaceID, relationID}
	return []crossspacemodel.CrossSpaceSyncDirection{{}}, nil
}

func (s *crossSpaceSyncHTTPTestStore) ListCrossSpaceSyncRuns(_ context.Context, _ authz.Subject, _ string, spaceID, relationID, direction string, input crossspacemodel.ReceiptPageQuery) (crossspacemodel.CrossSpaceSyncRunPage, error) {
	s.path, s.page = [3]string{spaceID, relationID, direction}, input
	return crossspacemodel.CrossSpaceSyncRunPage{Items: []crossspacemodel.CrossSpaceSyncRun{}, NextCursor: "next"}, nil
}

func (s *crossSpaceSyncHTTPTestStore) SetCrossSpaceSyncGrant(_ context.Context, _ authz.Subject, _ string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceSyncGrantInput) (crossspacemodel.CrossSpaceSyncDirection, error) {
	s.path, s.grant = [3]string{spaceID, relationID, direction}, input
	return crossspacemodel.CrossSpaceSyncDirection{}, nil
}

func (s *crossSpaceSyncHTTPTestStore) SetCrossSpaceSyncRule(_ context.Context, _ authz.Subject, _ string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceSyncRuleInput) (crossspacemodel.CrossSpaceSyncDirection, error) {
	s.path, s.rule = [3]string{spaceID, relationID, direction}, input
	return crossspacemodel.CrossSpaceSyncDirection{}, nil
}

func TestCrossSpaceSyncRequestValidation(t *testing.T) {
	data := &crossSpaceSyncHTTPTestStore{}
	server := signedInTestServer(t, data)
	const base = "/open/v1/spaces/space-a/cross-space-relations/relation-a/sync"
	const direction = "/source_to_target"
	send := func(method, path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, base+path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	for _, tc := range []struct{ path, body string }{
		{"/grant", `{"enabled":false}`},
		{"/grant", `{"expectedRevision":0,"enabled":null}`},
		{"/grant", `{"expectedRevision":0,"enabled":true,"fieldIds":[null]}`},
		{"/rule", `{"expectedRevision":0,"enabled":true}`},
		{"/rule", `{"expectedRevision":0,"expectedGrantRevision":1,"enabled":true,"mappings":[null]}`},
		{"/rule", `{"expectedRevision":0,"expectedGrantRevision":1,"enabled":true,"mappings":[{"sourceFieldId":"phase","targetFieldId":"stage","options":{"one":"a","one":"b"}}]}`},
		{"/rule", `{"expectedRevision":0,"expectedGrantRevision":1,"enabled":true,"mappings":[{"sourceFieldId":"phase","targetFieldId":"stage","options":{"one":null}}]}`},
	} {
		response := send(http.MethodPut, direction+tc.path, tc.body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) || data.path[0] != "" {
			t.Errorf("invalid body %s reached storage or returned %d: %s", tc.body, response.Code, response.Body)
		}
	}
	response := send(http.MethodGet, "", "")
	if response.Code != http.StatusOK || data.path != [3]string{"space-a", "relation-a"} {
		t.Fatalf("list returned %d %s, path %v", response.Code, response.Body, data.path)
	}
	response = send(http.MethodPut, direction+"/grant", `{"expectedRevision":0,"enabled":true,"workflowIds":["flow"],"fieldIds":["phase"]}`)
	if response.Code != http.StatusOK || data.path != [3]string{"space-a", "relation-a", "source_to_target"} || !data.grant.Enabled || len(data.grant.FieldIDs) != 1 || data.grant.FieldIDs[0] != "phase" {
		t.Fatalf("grant returned %d %s, path %v and input %+v", response.Code, response.Body, data.path, data.grant)
	}
	response = send(http.MethodPut, "/target_to_source/rule", `{"expectedRevision":0,"expectedGrantRevision":2,"enabled":true,"mappings":[{"sourceFieldId":"phase","targetFieldId":"stage","options":{"a":"one","A":"two"}}]}`)
	if response.Code != http.StatusOK || data.path != [3]string{"space-a", "relation-a", "target_to_source"} ||
		data.rule.ExpectedGrantRevision != 2 || len(data.rule.Mappings) != 1 || data.rule.Mappings[0].Options["A"] != "two" || data.rule.Mappings[0].Options["a"] != "one" {
		t.Fatalf("rule returned %d %s, path %v and input %+v", response.Code, response.Body, data.path, data.rule)
	}
	response = send(http.MethodGet, direction+"/runs?limit=3&cursor=previous", "")
	if response.Code != http.StatusOK || data.path != [3]string{"space-a", "relation-a", "source_to_target"} ||
		data.page != (crossspacemodel.ReceiptPageQuery{Limit: 3, Cursor: "previous"}) || !strings.Contains(response.Body.String(), `"nextCursor":"next"`) {
		t.Fatalf("receipt list returned %d %s, path %v and page %+v", response.Code, response.Body, data.path, data.page)
	}
	response = send(http.MethodGet, direction+"/runs?limit=1&limit=2", "")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("duplicate receipt limit returned %d %s", response.Code, response.Body)
	}
}
