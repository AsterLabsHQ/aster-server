package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type workItemFlowTestStore struct {
	workItemTestService
	actor   testworld.Actor
	project string
	item    workitembiz.CreateWorkItemInput
	changed workitembiz.UpdateWorkItemInput
}

func (s *workItemFlowTestStore) CreateWorkItem(_ context.Context, actor workitembiz.Actor, project string, input workitembiz.CreateWorkItemInput, _ string) (workitembiz.Record, error) {
	s.actor, s.project, s.item = workItemActorPrincipal(actor), project, input
	return workitembiz.Record{ID: "item", WorkflowID: input.WorkflowID}, nil
}

func (s *workItemFlowTestStore) UpdateWorkItem(_ context.Context, actor workitembiz.Actor, project, itemID string, input workitembiz.UpdateWorkItemInput) (workitembiz.Record, error) {
	s.actor, s.project, s.changed = workItemActorPrincipal(actor), project, input
	return workitembiz.Record{ID: itemID, WorkItemRevision: input.Revision}, nil
}

func TestWorkItemFlowCommandInputs(t *testing.T) {
	data := &workItemFlowTestStore{}
	server := signedInTestServer(t, data)
	const records = "/open/v1/projects/project/records"
	for _, tc := range []struct {
		method, path, body string
		status             int
		contains           string
	}{
		{http.MethodPost, records, `{"typeId":"bug","title":"Defect","workflowId":"a/b"}`, 400, "invalid_identifier"},
		{http.MethodPost, records, `{"typeId":"bug","title":"Defect","workflowId":"urgent","roleAssignments":{"qa":null}}`, 400, "invalid_role_assignments"},
		{http.MethodPost, records, `{"typeId":"bug","title":"Defect","workflowId":"urgent","roleAssignments":{"qa":["qa-member"]}}`, 201, `"workflowId":"urgent"`},
		{http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"done","transitionValues":{"bad/id":"value"}}`, 400, "invalid_identifier"},
		{http.MethodPatch, records + "/" + httpTestRecordID, `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","status":"done","transitionValues":{"note":"verified"}}`, 200, `"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
			t.Fatalf("%s %s got %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
	if data.item.WorkflowID != "urgent" || len(data.item.RoleAssignments["qa"]) != 1 ||
		string(data.changed.TransitionValues["note"]) != `"verified"` || data.actor.MemberID != "member" {
		t.Fatalf("workflow inputs lost: %+v", data)
	}
}
