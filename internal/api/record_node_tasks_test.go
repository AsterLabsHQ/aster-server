package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/tools/testworld"
)

const testTaskNodeBindingRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type recordNodeTaskHTTPStore struct {
	testStore
	actor  testworld.Actor
	node   string
	input  domainplanning.SetRecordTaskNodeInput
	writes int
}

func (s *recordNodeTaskHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *recordNodeTaskHTTPStore) ListRecordNodeTasks(_ context.Context, actor planningcontract.Actor, _, _, node string) (domainplanning.RecordNodeTasks, error) {
	s.actor, s.node = planningActorPrincipal(actor), node
	return domainplanning.RecordNodeTasks{Items: []domainplanning.RecordNodeTask{}, CanManage: true}, nil
}

func (s *recordNodeTaskHTTPStore) GetRecordTaskNodeBinding(_ context.Context, actor planningcontract.Actor, _, _, task string) (domainplanning.RecordTaskNodeBinding, error) {
	s.actor = planningActorPrincipal(actor)
	return domainplanning.RecordTaskNodeBinding{TaskID: task, BindingRevision: testTaskNodeBindingRevision}, nil
}

func (s *recordNodeTaskHTTPStore) SetRecordTaskNode(_ context.Context, actor planningcontract.Actor, _, _, task string, input domainplanning.SetRecordTaskNodeInput) (domainplanning.RecordTaskNodeBinding, error) {
	s.actor, s.input = planningActorPrincipal(actor), input
	s.writes++
	return domainplanning.RecordTaskNodeBinding{TaskID: task, NodeID: input.NodeID, BindingRevision: input.BindingRevision}, nil
}

func TestRecordNodeTaskHTTP(t *testing.T) {
	data := &recordNodeTaskHTTPStore{}
	server := testServer(t, data)
	const root = "/open/v1/projects/project/records/" + httpTestRecordID
	const set = root + "/tasks/" + httpTestPeerRecordID + "/node"
	request := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, body, response.Code, want, response.Body)
		}
		return response
	}
	response := request(http.MethodGet, root+"/nodes/review/tasks", oauthTestAccessToken, "", http.StatusOK)
	if !data.actor.IsApplication() || data.node != "review" || !strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("unexpected node task list: %s", response.Body)
	}
	response = request(http.MethodGet, set, oauthTestAccessToken, "", http.StatusOK)
	if !data.actor.IsApplication() || !strings.Contains(response.Body.String(), `"bindingRevision":"`+testTaskNodeBindingRevision+`"`) ||
		strings.Contains(response.Body.String(), `"nodeId"`) {
		t.Fatalf("unbound task could not issue an opaque revision: %s", response.Body)
	}
	const mutationPrefix = `{"bindingRevision":"` + testTaskNodeBindingRevision + `",`
	for _, body := range []string{
		`{"recordRevision":1,"taskRevision":2,"nodeId":null}`,
		`{"bindingRevision":1,"nodeId":null}`,
		`{"bindingRevision":"not-a-binding","nodeId":null}`,
		`{"bindingRevision":"` + testTaskNodeBindingRevision + `"}`,
		mutationPrefix + `"nodeId":""}`,
		mutationPrefix + `"nodeId":"!"}`,
		mutationPrefix + `"nodeId":"review","nodeId":null}`,
		mutationPrefix + `"nodeId":null,"ownerId":"other"}`,
	} {
		request(http.MethodPut, set, testToken, body, http.StatusBadRequest)
	}
	invalidTask := request(http.MethodPut, root+"/tasks/legacy-task/node", testToken,
		mutationPrefix+`"nodeId":"review"}`, http.StatusBadRequest)
	if !strings.Contains(invalidTask.Body.String(), `"code":"invalid_path"`) {
		t.Fatalf("invalid task path returned the wrong error: %s", invalidTask.Body)
	}
	if data.writes != 0 {
		t.Fatalf("invalid commands reached storage: %d", data.writes)
	}
	request(http.MethodPut, set, oauthTestAccessToken, mutationPrefix+`"nodeId":"review"}`, http.StatusOK)
	if !data.actor.IsApplication() || data.input.NodeID != "review" || data.input.BindingRevision != testTaskNodeBindingRevision {
		t.Fatalf("unexpected binding command: %+v", data.input)
	}
	request(http.MethodPut, set, testToken, mutationPrefix+`"nodeId":null}`, http.StatusOK)
	if data.actor.MemberID != "member" || data.input.NodeID != "" || data.input.BindingRevision != testTaskNodeBindingRevision {
		t.Fatalf("explicit detach lost: %+v", data.input)
	}
	request(http.MethodPost, "/open/v1/projects/project/records", testToken,
		`{"typeId":"task","title":"Review input","ownerNodeId":"review"}`, http.StatusBadRequest)
	request(http.MethodPost, "/open/v1/projects/project/records", testToken,
		`{"typeId":"task","title":"Review input","ownerId":"`+httpTestRecordID+`","ownerNodeId":"review"}`, http.StatusCreated)
	if data.testStore.input.OwnerID != httpTestRecordID || data.testStore.input.OwnerNodeID != "review" {
		t.Fatalf("node assignment lost on ordinary task creation: %+v", data.testStore.input)
	}
}
