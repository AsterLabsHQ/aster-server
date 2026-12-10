package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	domainreview "ones.local/backend/internal/domain/review"
)

type recordReviewElementHTTPStore struct {
	applicationHTTPTestStore
	actor                     domainreview.Actor
	projectID, recordID, node string
	trim                      domainreview.TrimRecordReviewElementInput
	add                       domainreview.AddRecordReviewElementInput
	changes                   int
}

func (s *recordReviewElementHTTPStore) TrimRecordReviewElement(_ context.Context, actor domainreview.Actor, projectID, recordID, nodeID string, input domainreview.TrimRecordReviewElementInput) (json.RawMessage, error) {
	s.actor, s.projectID, s.recordID, s.node = actor, projectID, recordID, nodeID
	s.trim = input
	s.changes++
	return json.Marshal(configmodel.RecordNodeFlow{RecordID: recordID})
}

func (s *recordReviewElementHTTPStore) AddRecordReviewElement(_ context.Context, actor domainreview.Actor, projectID, recordID, nodeID string, input domainreview.AddRecordReviewElementInput) (json.RawMessage, error) {
	s.actor, s.projectID, s.recordID, s.node = actor, projectID, recordID, nodeID
	s.add = input
	s.changes++
	return json.Marshal(configmodel.RecordNodeFlow{RecordID: recordID})
}

func (s *recordReviewElementHTTPStore) RaiseRecordReviewIssue(_ context.Context, _ domainreview.Actor, _, _, _ string, _ domainreview.RaiseRecordReviewIssueInput) (domainreview.RaisedRecordReviewIssue, error) {
	return domainreview.RaisedRecordReviewIssue{}, nil
}

func (s *recordReviewElementHTTPStore) RecordReviewIssues(_ context.Context, _ domainreview.Actor, _, _, _ string, _ int, _ domainreview.RecordReviewIssueQuery) (domainreview.RecordReviewIssuePage, error) {
	return domainreview.RecordReviewIssuePage{}, nil
}

const (
	httpTestReviewTrimRevision      = "4141414141414141414141414141414141414141414141414141414141414141"
	httpTestReviewAddRevision       = "5151515151515151515151515151515151515151515151515151515151515151"
	httpTestReviewIssueRevision     = "6161616161616161616161616161616161616161616161616161616161616161"
	httpTestNextReviewIssueRevision = "7171717171717171717171717171717171717171717171717171717171717171"
)

func TestRecordReviewElementMutationRoutes(t *testing.T) {
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review/review-elements:"
	const trim = `{"revision":"` + httpTestReviewTrimRevision + `","attempt":2,"deliverableId":"` + httpTestPeerRecordID + `"}`
	const add = `{"revision":"` + httpTestReviewAddRevision + `","attempt":2,"elementKey":"checklist"}`
	data := &recordReviewElementHTTPStore{}
	server := testServer(t, data)
	send := func(action, token, payload string, want int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path+action, strings.NewReader(payload))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", action, response.Code, want, response.Body)
		}
		if want == http.StatusOK && !strings.Contains(response.Body.String(), `"recordId":"`+httpTestRecordID+`"`) {
			t.Fatalf("mutation response lost its source: %s", response.Body)
		}
	}
	send("trim", oauthTestAccessToken, trim, http.StatusForbidden)
	send("trim", testToken, `{"revision":4,"attempt":2,"deliverableId":"`+httpTestPeerRecordID+`"}`, http.StatusBadRequest)
	send("add", oauthTestAccessToken, add, http.StatusForbidden)
	send("trim", testToken, `{"revision":"`+httpTestReviewTrimRevision+`","attempt":2,"deliverableId":"legacy-id"}`, http.StatusBadRequest)
	send("trim", testToken, `{"revision":"`+httpTestReviewTrimRevision+`","attempt":2,"deliverableId":null}`, http.StatusBadRequest)
	send("trim", testToken, `{"revision":"`+httpTestReviewTrimRevision+`","Revision":5,"attempt":2,"deliverableId":"`+httpTestPeerRecordID+`"}`, http.StatusBadRequest)
	send("add", testToken, `{"revision":"`+httpTestReviewAddRevision+`","attempt":0,"elementKey":"checklist"}`, http.StatusBadRequest)
	send("add", testToken, `{"revision":"`+httpTestReviewAddRevision+`","attempt":2,"elementKey":"bad/checklist"}`, http.StatusBadRequest)
	send("add", testToken, `{"revision":"`+httpTestReviewAddRevision+`","attempt":2,"elementKey":"checklist","title":"unexpected"}`, http.StatusBadRequest)
	if data.changes != 0 {
		t.Fatalf("invalid or application commands reached storage: %+v", data)
	}
	send("trim", testToken, trim, http.StatusOK)
	send("add", testToken, add, http.StatusOK)
	if data.changes != 2 || data.actor.MemberID() != "member" || data.projectID != "project" ||
		data.recordID != httpTestRecordID || data.node != "review" || data.trim.Revision != httpTestReviewTrimRevision || data.trim.Attempt != 2 ||
		data.trim.DeliverableID != httpTestPeerRecordID || data.add.Revision != httpTestReviewAddRevision || data.add.Attempt != 2 || data.add.ElementKey != "checklist" {
		t.Fatalf("transport changed the authorized mutation inputs: %+v", data)
	}
}

func TestTrimmedReviewElementConfigurationTransport(t *testing.T) {
	for _, test := range []struct {
		input string
		valid bool
	}{
		{`{"trimmedNodeElementKeys":{"review":["checklist"],"inspect":[]}}`, true},
		{`{"trimmedNodeElementKeys":{"review":null}}`, false},
		{`{"trimmedNodeElementKeys":{"review":["checklist","checklist"]}}`, false},
		{`{"trimmedNodeElementKeys":{"invalid/node":["checklist"]}}`, false},
	} {
		for _, project := range []bool{false, true} {
			if err := (service{}).definitionHandler().ValidateDefinitionSimulationJSON([]byte(test.input), project); (err == nil) != test.valid {
				t.Fatalf("project=%t: %s got %v, want accepted=%t", project, test.input, err, test.valid)
			}
		}
	}
	for _, test := range []struct {
		fields string
		valid  bool
	}{
		{`"trimRoleIds":["reviewer","lead"]`, true},
		{`"trimRoleIds":["reviewer","reviewer"]`, false},
		{`"trimRoleIds":null`, false},
		{`"TrimRoleIds":["reviewer"]`, false},
	} {
		input := `{"workflows":[{"nodeFlow":{"nodes":[{` + test.fields + `}]}}]}`
		if err := validateConfigurationJSON([]byte(input)); (err == nil) != test.valid {
			t.Fatalf("%s got %v, want accepted=%t", test.fields, err, test.valid)
		}
	}
}
