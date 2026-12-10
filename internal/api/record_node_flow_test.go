package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/testworld"
)

const (
	initialNodeFlowRevision = "4444444444444444444444444444444444444444444444444444444444444444"
	nextNodeFlowRevision    = "5555555555555555555555555555555555555555555555555555555555555555"
)

type nodeFlowTestStore struct {
	workItemTestService
	actor                             testworld.Actor
	project                           string
	record                            string
	node                              string
	input                             domainworkitem.RecordNodeActionInput
	owners                            domainworkitem.SetRecordNodeAssigneesInput
	key, notificationToken, withdrawn string
}

func (s *nodeFlowTestStore) RecordNodeSubmissionFlow(_ context.Context, actor domainworkitem.Actor, projectID, recordID string) (configmodel.RecordNodeFlow, error) {
	s.actor, s.project, s.record = workItemActorPrincipal(actor), projectID, recordID
	return configmodel.RecordNodeFlow{RecordID: recordID, Revision: 4, SubmissionProfile: "standard", Nodes: []configmodel.RecordNode{
		{NodeID: "review", SubmissionRevision: initialNodeFlowRevision},
	}}, nil
}

func (s *nodeFlowTestStore) EnqueueRecordNodeIntent(_ context.Context, actor domainworkitem.Actor, projectID, recordID, nodeID string,
	key string, input domainworkitem.RecordNodeActionInput,
) (domainworkitem.RecordNodeIntentReceipt, error) {
	s.actor, s.project, s.record, s.node, s.input, s.key = workItemActorPrincipal(actor), projectID, recordID, nodeID, input, key
	return fixtureNodeIntentReceipt(), nil
}

func (s *nodeFlowTestStore) EnqueueRecordNodeNotificationIntent(ctx context.Context, actor domainworkitem.Actor, projectID, recordID, nodeID string,
	key, token string, input domainworkitem.RecordNodeActionInput,
) (domainworkitem.RecordNodeIntentReceipt, error) {
	s.notificationToken = token
	return s.EnqueueRecordNodeIntent(ctx, actor, projectID, recordID, nodeID, key, input)
}

func (s *nodeFlowTestStore) WithdrawRecordNodeIntent(_ context.Context, actor domainworkitem.Actor, projectID, intentID string) (domainworkitem.RecordNodeIntentReceipt, error) {
	s.actor, s.project, s.withdrawn = workItemActorPrincipal(actor), projectID, intentID
	return fixtureNodeIntentReceipt(), nil
}

func fixtureNodeIntentReceipt() domainworkitem.RecordNodeIntentReceipt {
	accepted := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	return domainworkitem.RecordNodeIntentReceipt{ID: httpTestRecordID, AcceptedAt: accepted, ExpiresAt: accepted.Add(time.Minute)}
}

func (s *nodeFlowTestStore) SetRecordNodeAssignees(_ context.Context, actor domainworkitem.Actor, projectID, recordID, nodeID string, input domainworkitem.SetRecordNodeAssigneesInput) (configmodel.RecordNodeFlow, error) {
	s.actor, s.project, s.record, s.node, s.owners = workItemActorPrincipal(actor), projectID, recordID, nodeID, input
	return configmodel.RecordNodeFlow{RecordID: recordID, Revision: 5}, nil
}

func TestNodeFlowAssigneeReplacementContract(t *testing.T) {
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review/assignees"
	repo := &nodeFlowTestStore{}
	s := testServer(t, repo)
	const update = `{"revision":"` + initialNodeFlowRevision + `"`
	for _, body := range []string{
		update + `}`, update + `,"memberIds":null}`, `{"revision":4,"memberIds":[]}`,
		update + `,"memberIds":["invalid/id"]}`, update + `,"memberIds":[],"memberIds":["extra"]}`,
		update + `,"memberIds":[],"roleId":""}`, update + `,"memberIds":[],"roleId":"invalid/id"}`,
		update + `,"memberIds":[],"roleId":null}`, update + `,"memberIds":[],"roleId":"lead","roleID":"qa"}`,
	} {
		res := serveBusinessLineRequest(s, http.MethodPut, path, testToken, body)
		if res.Code != http.StatusBadRequest || repo.node != "" {
			t.Fatalf("invalid assignee replacement reached storage: %d %s", res.Code, res.Body)
		}
	}
	res := serveBusinessLineRequest(s, http.MethodPut, path, testToken, update+`,"memberIds":[]}`)
	if res.Code != http.StatusOK || repo.owners.Revision != initialNodeFlowRevision || repo.owners.RoleID != "" || repo.owners.MemberIDs == nil || len(repo.owners.MemberIDs) != 0 ||
		repo.actor.TenantID != "tenant" || repo.actor.MemberID != "member" || repo.project != "project" || repo.record != httpTestRecordID || repo.node != "review" {
		t.Fatalf("assignee replacement lost empty-array intent or scope: %d %s, input %+v", res.Code, res.Body, repo.owners)
	}
	res = serveBusinessLineRequest(s, http.MethodPut, path, testToken, `{"revision":"`+nextNodeFlowRevision+`","memberIds":[],"roleId":"reviewers"}`)
	if res.Code != http.StatusOK || repo.owners.Revision != nextNodeFlowRevision || repo.owners.RoleID != "reviewers" ||
		repo.owners.MemberIDs == nil || len(repo.owners.MemberIDs) != 0 {
		t.Fatalf("linked role replacement lost the selected role or clear intent: %d %s, input %+v", res.Code, res.Body, repo.owners)
	}
}

func TestNodeFlowRoutesPreserveScopeAndAttempt(t *testing.T) {
	data := &nodeFlowTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow"
	const confirm = `{"action":"confirm","revision":"` + initialNodeFlowRevision + `"`
	tests := []struct {
		method string
		path   string
		body   string
		status int
		want   string
	}{
		{http.MethodGet, path, "", 200, `"submissionRevision":"` + initialNodeFlowRevision + `"`},
		{http.MethodPost, path + "/nodes/review:act", confirm + `,"attempt":0}`, 400, "invalid_node_action"},
		{http.MethodPost, path + "/nodes/review:act", confirm + `,"attempt":1,"values":{"bad/key":"x"}}`, 400, "invalid_identifier"},
		{http.MethodPost, path + "/nodes/review:act", `{"action":"return","revision":"` + initialNodeFlowRevision + `","attempt":2,"targetNodeId":"intake","reason":"Needs work"}`, 202, `"acceptedAt"`},
	}
	for _, tc := range tests {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", "node.once")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.want) {
			t.Fatalf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
		if strings.Contains(response.Body.String(), `"revision":`) {
			t.Fatalf("%s %s exposed the raw work item revision: %s", tc.method, tc.path, response.Body)
		}
	}
	if data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.project != "project" || data.record != httpTestRecordID ||
		data.node != "review" || data.input.Revision != initialNodeFlowRevision || data.input.Attempt != 2 || data.input.TargetNodeID != "intake" || data.key != "node.once" {
		t.Fatalf("node action lost scope or attempt: %+v", data)
	}
}

func TestNodeFlowOverrideConfirmationContract(t *testing.T) {
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review:act"
	const override = `{"action":"override_confirm","revision":"` + initialNodeFlowRevision + `","attempt":2`
	for _, body := range []string{
		override + `}`,
		override + `,"reason":"   "}`,
		override + `,"reason":"\u0000"}`,
		override + `,"reason":"` + strings.Repeat("审", 1001) + `"}`,
		override + `,"reason":"Exceptional completion","targetNodeId":"intake"}`,
		override + `,"reason":"Exceptional completion","targetNodeId":""}`,
	} {
		repo := &nodeFlowTestStore{}
		res := serveBusinessLineRequest(testServer(t, repo), http.MethodPost, path, testToken, body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_node_action") || repo.input.Action != "" {
			t.Fatalf("invalid confirmation override returned %d: %s, input %+v", res.Code, res.Body, repo.input)
		}
	}

	repo := &nodeFlowTestStore{}
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(
		override+`,"reason":"Exceptional completion","values":{"review-notes":"Approved","resolved-note":null}}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "override.once")
	res := httptest.NewRecorder()
	testServer(t, repo).ServeHTTP(res, request)
	if res.Code != http.StatusAccepted || repo.input.Action != "override_confirm" || repo.input.Attempt != 2 ||
		repo.input.Reason != "Exceptional completion" || string(repo.input.Values["resolved-note"]) != "null" ||
		repo.project != "project" || repo.record != httpTestRecordID || repo.node != "review" || repo.key != "override.once" {
		t.Fatalf("valid confirmation override returned %d: %s, input %+v", res.Code, res.Body, repo.input)
	}
}

func TestNodeIntentNotificationAndWithdrawalHTTP(t *testing.T) {
	repo := &nodeFlowTestStore{}
	server := signedInTestServer(t, repo)
	const direct = "/open/v1/projects/project/records/" + httpTestRecordID + "/node-flow/nodes/review:act"
	const body = `{"action":"confirm","revision":"` + initialNodeFlowRevision + `","attempt":1}`
	submit := func(path, key, proof string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if proof != "" {
			req.Header.Set("Notification-Action-Token", proof)
		}
		out := httptest.NewRecorder()
		server.ServeHTTP(out, req)
		return out
	}
	if out := submit(direct, "", ""); out.Code != http.StatusBadRequest || repo.key != "" {
		t.Fatalf("missing key got %d %s", out.Code, out.Body)
	}
	if out := submit(direct+"FromNotification", "node.once", ""); out.Code != http.StatusNotFound || repo.key != "" {
		t.Fatalf("missing notification proof got %d %s", out.Code, out.Body)
	}
	out := submit(direct+"FromNotification", "node.once", "v3.scope.signature")
	if out.Code != http.StatusAccepted || repo.notificationToken != "v3.scope.signature" || repo.key != "node.once" ||
		repo.actor.MemberID != "member" || repo.record != httpTestRecordID || repo.node != "review" ||
		strings.Contains(out.Body.String(), `"state"`) || strings.Contains(out.Body.String(), `"revision"`) {
		t.Fatalf("notification scope or receipt wrong: %d %s", out.Code, out.Body)
	}
	const withdraw = "/open/v1/projects/project/record-node-intents/" + httpTestRecordID + ":withdraw"
	req := httptest.NewRequest(http.MethodPost, withdraw, nil)
	withdrawn := httptest.NewRecorder()
	server.ServeHTTP(withdrawn, req)
	if withdrawn.Code != http.StatusAccepted || repo.withdrawn != httpTestRecordID || withdrawn.Body.String() != out.Body.String() {
		t.Fatalf("immutable withdrawal receipt mismatch: %d %s", withdrawn.Code, withdrawn.Body)
	}
	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/project/record-node-intents/"+httpTestRecordID, nil)
	lookup := httptest.NewRecorder()
	server.ServeHTTP(lookup, req)
	if lookup.Code != http.StatusNotFound {
		t.Fatalf("an intent status read was exposed: %d %s", lookup.Code, lookup.Body)
	}
}
