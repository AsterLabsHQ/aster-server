package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type nodeFlowTestStore struct {
	Store
	actor   store.Principal
	project string
	record  string
	node    string
	input   store.RecordNodeActionInput
	owners  store.SetRecordNodeAssigneesInput
}

func (s *nodeFlowTestStore) RecordNodeFlow(_ context.Context, actor store.Principal, projectID, recordID string) (store.RecordNodeFlow, error) {
	s.actor, s.project, s.record = actor, projectID, recordID
	return store.RecordNodeFlow{RecordID: recordID, Revision: 4}, nil
}

func (s *nodeFlowTestStore) ActOnRecordNode(_ context.Context, actor store.Principal, projectID, recordID, nodeID string, input store.RecordNodeActionInput) (store.RecordNodeFlow, error) {
	s.actor, s.project, s.record, s.node, s.input = actor, projectID, recordID, nodeID, input
	return store.RecordNodeFlow{RecordID: recordID, Revision: input.Revision + 1}, nil
}

func (s *nodeFlowTestStore) SetRecordNodeAssignees(_ context.Context, actor store.Principal, projectID, recordID, nodeID string, input store.SetRecordNodeAssigneesInput) (store.RecordNodeFlow, error) {
	s.actor, s.project, s.record, s.node, s.owners = actor, projectID, recordID, nodeID, input
	return store.RecordNodeFlow{RecordID: recordID, Revision: input.Revision + 1}, nil
}

func TestNodeFlowAssigneeReplacementContract(t *testing.T) {
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review/assignees"
	repo := &nodeFlowTestStore{}
	s := testServer(t, repo, false)
	for _, body := range []string{
		`{"revision":4}`, `{"revision":4,"memberIds":null}`, `{"revision":0,"memberIds":[]}`,
		`{"revision":4,"memberIds":["invalid/id"]}`, `{"revision":4,"memberIds":[],"memberIds":["extra"]}`,
		`{"revision":4,"memberIds":[],"roleId":""}`, `{"revision":4,"memberIds":[],"roleId":"invalid/id"}`,
		`{"revision":4,"memberIds":[],"roleId":null}`, `{"revision":4,"memberIds":[],"roleId":"lead","roleID":"qa"}`,
	} {
		res := serveBusinessLineRequest(s, http.MethodPut, path, testToken, body)
		if res.Code != http.StatusBadRequest || repo.node != "" {
			t.Fatalf("invalid assignee replacement reached storage: %d %s", res.Code, res.Body)
		}
	}
	res := serveBusinessLineRequest(s, http.MethodPut, path, testToken, `{"revision":4,"memberIds":[]}`)
	if res.Code != http.StatusOK || repo.owners.Revision != 4 || repo.owners.RoleID != "" || repo.owners.MemberIDs == nil || len(repo.owners.MemberIDs) != 0 ||
		repo.actor.TenantID != "tenant" || repo.actor.MemberID != "member" || repo.project != "project" || repo.record != httpTestRecordID || repo.node != "review" {
		t.Fatalf("assignee replacement lost empty-array intent or scope: %d %s, input %+v", res.Code, res.Body, repo.owners)
	}
	res = serveBusinessLineRequest(s, http.MethodPut, path, testToken, `{"revision":5,"memberIds":[],"roleId":"reviewers"}`)
	if res.Code != http.StatusOK || repo.owners.Revision != 5 || repo.owners.RoleID != "reviewers" ||
		repo.owners.MemberIDs == nil || len(repo.owners.MemberIDs) != 0 {
		t.Fatalf("linked role replacement lost the selected role or clear intent: %d %s, input %+v", res.Code, res.Body, repo.owners)
	}
}

func TestNodeFlowRoutesPreserveScopeAndAttempt(t *testing.T) {
	data := &nodeFlowTestStore{}
	server := testServer(t, data, true)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow"
	tests := []struct {
		method string
		path   string
		body   string
		status int
		want   string
	}{
		{http.MethodGet, path, "", 200, `"revision":4`},
		{http.MethodPost, path + "/nodes/review:act", `{"action":"confirm","revision":4,"attempt":0}`, 400, "invalid_node_action"},
		{http.MethodPost, path + "/nodes/review:act", `{"action":"confirm","revision":4,"attempt":1,"values":{"bad/key":"x"}}`, 400, "invalid_identifier"},
		{http.MethodPost, path + "/nodes/review:act", `{"action":"return","revision":4,"attempt":2,"targetNodeId":"intake","reason":"Needs work"}`, 200, `"revision":5`},
	}
	for _, tc := range tests {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.want) {
			t.Fatalf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.project != "project" || data.record != httpTestRecordID ||
		data.node != "review" || data.input.Attempt != 2 || data.input.TargetNodeID != "intake" {
		t.Fatalf("node action lost scope or attempt: %+v", data)
	}
}

func TestNodeFlowOverrideConfirmationContract(t *testing.T) {
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review:act"
	const override = `{"action":"override_confirm","revision":4,"attempt":2`
	for _, body := range []string{
		override + `}`,
		override + `,"reason":"   "}`,
		override + `,"reason":"\u0000"}`,
		override + `,"reason":"` + strings.Repeat("审", 1001) + `"}`,
		override + `,"reason":"Exceptional completion","targetNodeId":"intake"}`,
		override + `,"reason":"Exceptional completion","targetNodeId":""}`,
	} {
		repo := &nodeFlowTestStore{}
		res := serveBusinessLineRequest(testServer(t, repo, false), http.MethodPost, path, testToken, body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_node_action") || repo.input.Action != "" {
			t.Fatalf("invalid confirmation override returned %d: %s, input %+v", res.Code, res.Body, repo.input)
		}
	}

	repo := &nodeFlowTestStore{}
	res := serveBusinessLineRequest(testServer(t, repo, false), http.MethodPost, path, testToken,
		override+`,"reason":"Exceptional completion","values":{"review-notes":"Approved","resolved-note":null}}`)
	if res.Code != http.StatusOK || repo.input.Action != "override_confirm" || repo.input.Attempt != 2 ||
		repo.input.Reason != "Exceptional completion" || string(repo.input.Values["resolved-note"]) != "null" ||
		repo.project != "project" || repo.record != httpTestRecordID || repo.node != "review" {
		t.Fatalf("valid confirmation override returned %d: %s, input %+v", res.Code, res.Body, repo.input)
	}
}
