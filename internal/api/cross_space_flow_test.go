package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/kernel/authz"
)

type crossSpaceFlowHTTPTestStore struct {
	crossSpaceTestService
	path  [3]string
	rules crossspacecontract.CrossSpaceFlowRulesInput
}

func (s *crossSpaceFlowHTTPTestStore) SetCrossSpaceFlowRules(_ context.Context, _ authz.Subject, _ string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceFlowRulesInput) (crossspacecontract.CrossSpaceFlowDirection, error) {
	s.path, s.rules = [3]string{spaceID, relationID, direction}, input
	return crossspacecontract.CrossSpaceFlowDirection{}, nil
}

func TestCrossSpaceFlowTriggerTransport(t *testing.T) {
	data := &crossSpaceFlowHTTPTestStore{}
	server := signedInTestServer(t, data)
	const route = "/open/v1/spaces/space-b/cross-space-relations/relation-a/sync/source_to_target/flow-rules"
	send := func(source, target string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, route, strings.NewReader(
			`{"expectedRevision":0,"expectedGrantRevision":2,"enabled":true,"rules":[{"name":"Automatic delivery","source":`+source+
				`,"target":`+target+`}]}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	for _, payload := range []string{
		`{"workflowId":"screening","kind":"node_activated"}`,
		`{"workflowId":"screening","kind":"status_transition","fromStatusId":"todo","toStatusId":"ready","nodeId":""}`,
		`{"workflowId":"review","kind":"node_completed","nodeId":"qa","fromStatusId":""}`,
		`{"workflowId":"review","kind":"node_completed","nodeId":null}`,
	} {
		response := send(payload, `{"workflowId":"delivery","fromStatusId":"todo","toStatusId":"ready"}`)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_json") || data.path[0] != "" {
			t.Errorf("source shape %s returned %d %s", payload, response.Code, response.Body)
		}
	}
	const nodeSource = `{"workflowId":"review","kind":"node_completed","nodeId":"qa"}`
	mixed := send(nodeSource, `{"workflowId":"delivery","nodeId":"handoff","fromStatusId":""}`)
	if mixed.Code != http.StatusBadRequest || data.path[0] != "" {
		t.Fatalf("mixed target returned %d %s, path=%v", mixed.Code, mixed.Body, data.path)
	}
	response := send(nodeSource, `{"workflowId":"delivery","fromStatusId":"todo","toStatusId":"ready"}`)
	if response.Code != http.StatusOK || data.path != [3]string{"space-b", "relation-a", "source_to_target"} ||
		len(data.rules.Rules) != 1 || data.rules.Rules[0].Source.NodeID != "qa" || data.rules.Rules[0].Target.ToStatusID != "ready" {
		t.Fatalf("valid trigger returned %d %s, path=%v input=%+v", response.Code, response.Body, data.path, data.rules)
	}
	response = send(nodeSource, `{"workflowId":"delivery","nodeId":"handoff"}`)
	if response.Code != http.StatusOK || data.rules.Rules[0].Target.NodeID != "handoff" || data.rules.Rules[0].Target.FromStatusID != "" {
		t.Fatalf("node target returned %d %s, input=%+v", response.Code, response.Body, data.rules)
	}
}
