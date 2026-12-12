package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
)

type crossSpaceViewCreateTestStore struct {
	crossSpaceTestService
	workItemTestService
	query    crossspacecontract.CrossSpaceLinkQueryInput
	created  domainworkitem.CreateWorkItemInput
	project  string
	retryKey string
}

func (s *crossSpaceViewCreateTestStore) ListCrossSpaceRelatedViewCreateOptions(_ context.Context, _ authz.Subject, _ string, _, _ string,
	input crossspacecontract.CrossSpaceLinkQueryInput) (crossspacecontract.CrossSpaceRelatedViewCreateOptions, error) {
	s.query = input
	return crossspacecontract.CrossSpaceRelatedViewCreateOptions{Items: []crossspacecontract.CrossSpaceRelatedViewCreateOption{{ProjectID: "peer", TypeID: "test-type", ConfigRevision: 5}},
		Guard: &crossspacecontract.CrossSpaceRelatedViewGuard{ViewID: input.ViewID, SourceID: input.SourceID, Snapshot: strings.Repeat("A", 43), ExpectedConfigRevision: 2,
			ExpectedCrossSpaceFieldBindingsRevision: 1, ExpectedRelationRevision: 3}}, nil
}

func (s *crossSpaceViewCreateTestStore) CreateWorkItem(_ context.Context, _ domainworkitem.Actor, project string, input domainworkitem.CreateWorkItemInput, key string) (domainworkitem.Record, error) {
	s.created, s.project, s.retryKey = input, project, key
	return domainworkitem.Record{ID: httpTestRecordID}, nil
}

func TestCreateRecordFromCrossSpaceRelatedViewTransport(t *testing.T) {
	data := &crossSpaceViewCreateTestStore{}
	server := signedInTestServer(t, data)
	base := "/open/v1/projects/source/records/" + httpTestRecordID + "/cross-space-related-view-create-options"
	request := httptest.NewRequest(http.MethodGet, base+"?viewId=summary&sourceId=primary&limit=3&cursor=next", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || data.query != (crossspacecontract.CrossSpaceLinkQueryInput{ViewID: "summary", SourceID: "primary", Limit: 3, Cursor: "next"}) ||
		!strings.Contains(response.Body.String(), `"guard":{"viewId":"summary","sourceId":"primary","snapshot":`) {
		t.Fatalf("unexpected options response: %d %s", response.Code, response.Body)
	}
	guard := `{"anchorProjectId":"source","anchorRecordId":"` + httpTestRecordID + `","viewId":"summary","sourceId":"primary","snapshot":"` + strings.Repeat("A", 43) +
		`","expectedConfigRevision":2,"expectedCrossSpaceFieldBindingsRevision":1,"expectedRelationRevision":3}`
	body := `{"typeId":"test-type","title":"new item","expectedConfigRevision":5,"crossSpaceRelatedView":` + guard + `}`
	for _, check := range []struct {
		body, key, errorCode string
		status               int
	}{
		{body, "", "invalid_idempotency_key", http.StatusBadRequest},
		{strings.Replace(body, `"expectedConfigRevision":5,`, "", 1), "retry-view", "invalid_revision", http.StatusBadRequest},
		{strings.Replace(body, `,"expectedRelationRevision":3`, "", 1), "retry-view", "invalid_json", http.StatusBadRequest},
		{strings.Replace(body, `,"sourceId":"primary"`, "", 1), "retry-view", "invalid_json", http.StatusBadRequest},
		{strings.Replace(body, `"source"`, `"peer"`, 1), "retry-view", "invalid_cross_space_view_guard", http.StatusBadRequest},
		{body, "retry-view", "", http.StatusCreated},
	} {
		request = httptest.NewRequest(http.MethodPost, "/open/v1/projects/peer/records", strings.NewReader(check.body))
		request.Header.Set("Content-Type", "application/json")
		if check.key != "" {
			request.Header.Set("Idempotency-Key", check.key)
		}
		response = httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != check.status || (check.errorCode != "" && !strings.Contains(response.Body.String(), `"code":"`+check.errorCode+`"`)) {
			t.Fatalf("expected status %d (%s), got %d %s", check.status, check.errorCode, response.Code, response.Body)
		}
	}
	if data.project != "peer" || data.retryKey != "retry-view" || data.created.CrossSpaceRelatedView == nil ||
		data.created.CrossSpaceRelatedView.AnchorRecordID != httpTestRecordID || data.created.CrossSpaceRelatedView.SourceID != "primary" ||
		data.created.CrossSpaceRelatedView.ExpectedRelationRevision != 3 {
		t.Fatalf("request did not reach the normal record create path: %+v", data.created)
	}
}
