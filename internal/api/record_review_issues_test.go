package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	domainreview "ones.local/backend/internal/domain/review"
)

type recordReviewIssueHTTPStore struct {
	applicationHTTPTestStore
	actor                     domainreview.Actor
	projectID, recordID, node string
	raise                     domainreview.RaiseRecordReviewIssueInput
	page                      domainreview.RecordReviewIssueQuery
	attempt                   int
	reads, writes             int
}

func (s *recordReviewIssueHTTPStore) TrimRecordReviewElement(_ context.Context, _ domainreview.Actor, _, _, _ string, _ domainreview.TrimRecordReviewElementInput) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (s *recordReviewIssueHTTPStore) AddRecordReviewElement(_ context.Context, _ domainreview.Actor, _, _, _ string, _ domainreview.AddRecordReviewElementInput) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (s *recordReviewIssueHTTPStore) RaiseRecordReviewIssue(_ context.Context, actor domainreview.Actor, projectID, recordID, node string, in domainreview.RaiseRecordReviewIssueInput) (domainreview.RaisedRecordReviewIssue, error) {
	s.writes++
	s.actor, s.projectID, s.recordID, s.node, s.raise = actor, projectID, recordID, node, in
	return domainreview.RaisedRecordReviewIssue{SourceNodeRevision: httpTestNextReviewIssueRevision, Issue: domainreview.RecordReviewIssue{
		RecordID: httpTestPeerRecordID, TypeID: "issue", Title: in.Title, Status: "todo", AssigneeIDs: in.AssigneeIDs,
		WorkflowID: "review-flow", Attempt: in.Attempt, RaisedAt: time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC),
	}}, nil
}

func (s *recordReviewIssueHTTPStore) RecordReviewIssues(_ context.Context, actor domainreview.Actor, projectID, recordID, node string, attempt int, query domainreview.RecordReviewIssueQuery) (domainreview.RecordReviewIssuePage, error) {
	s.reads++
	s.actor, s.projectID, s.recordID, s.node, s.attempt, s.page = actor, projectID, recordID, node, attempt, query
	return domainreview.RecordReviewIssuePage{NextCursor: "next"}, nil
}

func TestReviewIssueHTTPTransport(t *testing.T) {
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review/review-issues"
	const command = `{"revision":"` + httpTestReviewIssueRevision + `","attempt":2,"title":"Review finding","values":{"note":null},"assigneeIds":["member"],"elementRecordId":"` + httpTestPeerRecordID + `"}`
	data := &recordReviewIssueHTTPStore{}
	server := testServer(t, data)
	send := func(method, query, token, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path+query, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, query, response.Code, status, response.Body)
		}
		return response
	}
	send(http.MethodPost, "", oauthTestAccessToken, command, http.StatusForbidden)
	for _, body := range []string{
		`{"revision":4,"attempt":2,"title":"Legacy"}`,
		`{"revision":"` + httpTestReviewIssueRevision + `","attempt":0,"title":"X"}`,
		`{"revision":"` + httpTestReviewIssueRevision + `","attempt":2}`,
		`{"revision":"` + httpTestReviewIssueRevision + `","attempt":2,"title":"X","elementRecordId":"legacy"}`,
		`{"revision":"` + httpTestReviewIssueRevision + `","attempt":2,"title":"X","assigneeIds":["member","member"]}`,
		`{"revision":"` + httpTestReviewIssueRevision + `","attempt":2,"title":"X","values":{"note":false,"note":true}}`,
		`{"revision":"` + httpTestReviewIssueRevision + `","attempt":2,"title":"X","typeId":"unconfigured"}`,
	} {
		send(http.MethodPost, "", testToken, body, http.StatusBadRequest)
	}
	for _, query := range []string{"", "?attempt=0", "?attempt=1&attempt=2", "?attempt=1&cursor=", "?attempt=1&count=true"} {
		send(http.MethodGet, query, testToken, "", http.StatusBadRequest)
	}
	if data.reads != 0 || data.writes != 0 {
		t.Fatalf("invalid commands reached storage: %+v", data)
	}
	created := send(http.MethodPost, "", testToken, command, http.StatusCreated)
	if !strings.Contains(created.Body.String(), `"sourceNodeRevision":"`+httpTestNextReviewIssueRevision+`"`) ||
		strings.Contains(created.Body.String(), `"sourceRevision"`) || strings.Contains(created.Body.String(), `"revision"`) || data.writes != 1 || data.actor.MemberID() != "member" ||
		data.raise.Attempt != 2 || data.raise.Revision != httpTestReviewIssueRevision || data.raise.ElementRecordID != httpTestPeerRecordID ||
		string(data.raise.Values["note"]) != "null" || len(data.raise.AssigneeIDs) != 1 {
		t.Fatalf("unexpected review issue command: %+v, %s", data, created.Body)
	}
	listed := send(http.MethodGet, "?attempt=2&cursor=prior&limit=10", oauthTestAccessToken, "", http.StatusOK)
	if data.reads != 1 || !data.actor.IsApplication() || data.attempt != 2 || data.page.Limit != 10 || data.page.Cursor != "prior" ||
		data.projectID != "project" || data.recordID != httpTestRecordID || data.node != "review" ||
		!strings.Contains(listed.Body.String(), `"items":[]`) || strings.Contains(listed.Body.String(), "total") {
		t.Fatalf("unexpected review issue page: %+v, %s", data, listed.Body)
	}
}

func TestReviewIssueConfigurationTransport(t *testing.T) {
	for _, test := range []struct {
		property string
		valid    bool
	}{
		{`"issues":{"typeId":"problem","relationId":"found-by"}`, true},
		{`"issues":{"typeId":"problem","relationId":"found-by","blockCompletion":"open_issues"}`, true},
		{`"issues":{"typeId":"problem","relationId":"found-by","blockCompletion":""}`, false},
		{`"issues":{"typeId":"problem","blockCompletion":"open_issues"}`, false},
		{`"Issues":{"typeId":"problem","relationId":"found-by"}`, false},
		{`"issues":{"typeId":"problem","relationId":"found-by","blockCompletion":null}`, false},
	} {
		json := []byte(`{"workflows":[{"nodeFlow":{"nodes":[{` + test.property + `}]}}]}`)
		if err := validateConfigurationJSON(json); (err == nil) != test.valid {
			t.Fatalf("project %s got %v, want accepted=%t", test.property, err, test.valid)
		}
		if err := (service{}).definitionHandler().ValidateTemplateDraftJSON([]byte(`{"definition":` + string(json) + `}`)); (err == nil) != test.valid {
			t.Fatalf("template %s got %v, want accepted=%t", test.property, err, test.valid)
		}
	}
}
