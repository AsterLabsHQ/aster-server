package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// recordBatchHTTPTestStore keeps the last request of a background batch.
type recordBatchHTTPTestStore struct {
	applicationHTTPTestStore
	workitemquery.ProjectReader
	input    *workitembiz.RecordBatchInput
	calls    []string
	handover workitembiz.MemberHandoverInput
}

func (s *recordBatchHTTPTestStore) CreateRecordBatch(_ context.Context, _ workitembiz.Actor, _ string, input workitembiz.RecordBatchInput) (workitembiz.RecordBatch, error) {
	s.input = &input
	return workitembiz.RecordBatch{ID: httpTestRecordID, Action: input.Action, Status: "queued", TotalItems: len(input.Items)}, nil
}

func (s *recordBatchHTTPTestStore) RecordBatches(_ context.Context, _ workitembiz.Actor, projectID string) (workitembiz.RecordBatchList, error) {
	s.calls = append(s.calls, "list "+projectID)
	return workitembiz.RecordBatchList{Items: []workitembiz.RecordBatch{}}, nil
}

func (s *recordBatchHTTPTestStore) RecordBatch(_ context.Context, _ workitembiz.Actor, _, batchID string) (workitembiz.RecordBatch, error) {
	s.calls = append(s.calls, "get "+batchID)
	return workitembiz.RecordBatch{}, nil
}

func (s *recordBatchHTTPTestStore) RecordBatchRejections(_ context.Context, _ workitembiz.Actor, _, batchID string) (workitembiz.RecordBatchRejectionList, error) {
	s.calls = append(s.calls, "rejections "+batchID)
	return workitembiz.RecordBatchRejectionList{}, nil
}

func (s *recordBatchHTTPTestStore) CancelRecordBatch(_ context.Context, _ workitembiz.Actor, _, batchID string) (workitembiz.RecordBatch, error) {
	s.calls = append(s.calls, "cancel "+batchID)
	return workitembiz.RecordBatch{}, nil
}

func TestRecordBatchRoutes(t *testing.T) {
	const path = "/open/v1/projects/project/record-batches"
	const items = `"expectedConfigRevision":2,"items":[{"id":"` + httpTestRecordID + `","revision":"` + batchTransitionHash + `"}]`
	data := &recordBatchHTTPTestStore{}
	if response := serveBatchTransitionRequest(testServer(t, data), path, oauthTestAccessToken, `{"action":"archive",`+items+`}`); response.Code != http.StatusForbidden || data.input != nil {
		t.Fatalf("an application started a batch: HTTP %d %s", response.Code, response.Body)
	}
	member := signedInTestServer(t, data)
	for body, status := range map[string]int{
		`{"action":"update",` + items + `,"values":{"amount":{"set":9007199254740993}},"assigneeIds":{"set":[]},"sprintId":null,"schedule":{"dueDate":"2027-01-29"}}`: http.StatusAccepted,
		`{"action":"transition",` + items + `,"status":"done","transitionValues":{"note":null}}`:                                                                      http.StatusAccepted,
		`{"action":"delete",` + items + `}`:                                                    http.StatusAccepted,
		`{"action":"delete",` + items + `,"previewHash":"x"}`:                                  http.StatusBadRequest,
		`{"action":"update",` + items + `,"schedule":{"end":"2027-01-29"}}`:                    http.StatusBadRequest,
		`{"action":"update",` + items + `,"action":"delete"}`:                                  http.StatusBadRequest,
		`{"action":"delete","expectedConfigRevision":2,"items":[{"id":"issue","status":"x"}]}`: http.StatusBadRequest,
	} {
		data.input = nil
		response := serveBatchTransitionRequest(member, path, "", body)
		if response.Code != status || (data.input != nil) != (status == http.StatusAccepted) {
			t.Errorf("%s got %d %s", body, response.Code, response.Body)
			continue
		}
		if data.input == nil {
			continue
		}
		if data.input.ExpectedConfigRevision != 2 || len(data.input.Items) != 1 || !strings.Contains(response.Body.String(), `"totalItems":1`) {
			t.Errorf("%s was read as %+v and answered %s", body, data.input, response.Body)
		}
		if data.input.Action == "update" && (!data.input.SprintID.Clear || string(data.input.Values["amount"].Set) != "9007199254740993" || data.input.AssigneeIDs == nil || data.input.AssigneeIDs.Set == nil || data.input.Schedule.DueDate != "2027-01-29") {
			t.Errorf("the changes were read as %+v", data.input.RecordBatchChanges)
		}
	}
	for _, call := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, path, http.StatusOK},
		{http.MethodGet, path + "/" + httpTestRecordID, http.StatusOK},
		{http.MethodGet, path + "/" + httpTestRecordID + "/rejections", http.StatusOK},
		{http.MethodPost, path + "/" + httpTestRecordID + ":cancel", http.StatusOK},
		{http.MethodGet, path + "?limit=1", http.StatusBadRequest},
		{http.MethodGet, path + "/not-a-uuid", http.StatusBadRequest},
	} {
		response := httptest.NewRecorder()
		member.ServeHTTP(response, httptest.NewRequest(call.method, call.path, nil))
		if response.Code != call.status {
			t.Errorf("%s %s got %d %s", call.method, call.path, response.Code, response.Body)
		}
	}
	if want := []string{"list project", "get " + httpTestRecordID, "rejections " + httpTestRecordID, "cancel " + httpTestRecordID}; !slices.Equal(data.calls, want) {
		t.Errorf("calls %v", data.calls)
	}
}

func (s *recordBatchHTTPTestStore) PreviewMemberHandover(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput) (workitemquery.MemberHandoverPreview, error) {
	s.calls = append(s.calls, "preview "+projectID)
	s.handover = input
	return workitemquery.MemberHandoverPreview{PreviewHash: batchTransitionHash, Rejections: []workitembiz.RecordBatchRejection{}}, nil
}

func (s *recordBatchHTTPTestStore) CreateMemberHandover(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput) (workitembiz.RecordBatch, error) {
	s.calls = append(s.calls, "submit "+projectID)
	s.handover = input
	return workitembiz.RecordBatch{ID: httpTestRecordID, Action: "update", Handover: true, Status: "queued", TotalItems: 1}, nil
}

func TestMemberHandoverRoutes(t *testing.T) {
	const path = "/open/v1/projects/project/member-handovers"
	const selection = `"memberId":"zhou","successorId":"chen","typeIds":["story"],"kinds":["roles","nodeOwners"]`
	const preview = "{" + selection + "}"
	const create = "{" + selection + `,"previewHash":"` + batchTransitionHash + `"}`
	data := &recordBatchHTTPTestStore{}
	app := testServer(t, data)
	for endpoint, body := range map[string]string{path: create, path + ":preview": preview} {
		if response := serveBatchTransitionRequest(app, endpoint, oauthTestAccessToken, body); response.Code != http.StatusForbidden {
			t.Fatalf("application admitted to %s: %d %s", endpoint, response.Code, response.Body)
		}
	}
	member := signedInTestServer(t, data)
	for _, body := range []string{create, `{"memberId":null}`, "{" + selection + `,"memberId":"other"}`, "{" + selection + `,"items":[]}`} {
		if response := serveBatchTransitionRequest(member, path+":preview", "", body); response.Code != http.StatusBadRequest {
			t.Errorf("preview admitted %s: %d %s", body, response.Code, response.Body)
		}
	}
	response := serveBatchTransitionRequest(member, path+":preview", "", preview)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(response.Body.String(), batchTransitionHash) || data.handover.MemberID != "zhou" ||
		data.handover.SuccessorID != "chen" || !slices.Equal(data.handover.Kinds, []string{"roles", "nodeOwners"}) ||
		!slices.Equal(data.handover.TypeIDs, []string{"story"}) {
		t.Fatalf("preview %+v: %d %s", data.handover, response.Code, response.Body)
	}
	response = serveBatchTransitionRequest(member, path, "", create)
	if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), `"handover":true`) ||
		data.handover.PreviewHash != batchTransitionHash || !slices.Equal(data.calls, []string{"preview project", "submit project"}) {
		t.Fatalf("handover %+v: %d %s", data.calls, response.Code, response.Body)
	}
}

type projectAccessHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor      definitionbiz.Actor
	projectID  string
	requestID  string
	key        string
	query      definitionquery.ProjectAccessRequestQuery
	submission definitionbiz.SubmitProjectAccessRequestInput
	decision   definitionbiz.DecideProjectAccessRequestInput
	withdrawal definitionbiz.WithdrawProjectAccessRequestInput
	request    definitionbiz.ProjectAccessRequest
	err        error
}

func (s *projectAccessHTTPStore) ProjectAccessAvailability(_ context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectAccessAvailability, error) {
	s.actor, s.projectID = actor, projectID
	return definitionbiz.ProjectAccessAvailability{ProjectName: "协作", CanRequest: true}, s.err
}

func (s *projectAccessHTTPStore) ProjectAccessRequests(_ context.Context, actor definitionbiz.Actor, projectID string, query definitionquery.ProjectAccessRequestQuery) (definitionquery.ProjectAccessRequestPage, error) {
	s.actor, s.projectID, s.query = actor, projectID, query
	return definitionquery.ProjectAccessRequestPage{}, s.err
}

func (s *projectAccessHTTPStore) ProjectAccessRequestDetail(_ context.Context, actor definitionbiz.Actor, projectID, requestID string) (definitionbiz.ProjectAccessRequest, error) {
	s.actor, s.projectID, s.requestID = actor, projectID, requestID
	return s.request, s.err
}

func (s *projectAccessHTTPStore) SubmitProjectAccessRequest(_ context.Context, actor definitionbiz.Actor, projectID, key string,
	input definitionbiz.SubmitProjectAccessRequestInput,
) (definitionbiz.ProjectAccessRequest, error) {
	s.actor, s.projectID, s.key, s.submission = actor, projectID, key, input
	return s.request, s.err
}

func (s *projectAccessHTTPStore) DecideProjectAccessRequest(_ context.Context, actor definitionbiz.Actor, projectID, requestID string,
	input definitionbiz.DecideProjectAccessRequestInput,
) (definitionbiz.ProjectAccessRequest, error) {
	s.actor, s.projectID, s.requestID, s.decision = actor, projectID, requestID, input
	return s.request, s.err
}

func (s *projectAccessHTTPStore) WithdrawProjectAccessRequest(_ context.Context, actor definitionbiz.Actor, projectID, requestID string,
	input definitionbiz.WithdrawProjectAccessRequestInput,
) (definitionbiz.ProjectAccessRequest, error) {
	s.actor, s.projectID, s.requestID, s.withdrawal = actor, projectID, requestID, input
	return s.request, s.err
}

func TestProjectAccessRequestRoutes(t *testing.T) {
	const project = "/open/v1/projects/project-a"
	const availability = project + "/access-availability"
	const requests = project + "/access-requests"
	const detail = requests + "/request-a"
	const decide = detail + ":decide"
	const withdraw = detail + ":withdraw"
	const submitBody = `{"requestedRole":"viewer"}`
	const approveBody = `{"expectedRevision":1,"decision":"approve","grantedRole":"editor"}`
	const withdrawBody = `{"expectedRevision":1}`
	data := &projectAccessHTTPStore{request: definitionbiz.ProjectAccessRequest{
		ID: "request-a", ApplicantMemberID: "member", ApplicantName: "申请人", RequestedRole: "viewer",
		Status: "pending", Revision: 1, CreatedAt: time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC),
	}}
	server := testServer(t, data)
	call := func(method, path, body, token string, status int, keys ...string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, key := range keys {
			req.Header.Add("Idempotency-Key", key)
		}
		resp := httptest.NewRecorder()
		server.ServeHTTP(resp, req)
		if resp.Code != status || resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s %s = %d %s, want %d and no-store", method, path, body, resp.Code, resp.Body, status)
		}
		return strings.TrimSpace(resp.Body.String())
	}
	for _, target := range []struct{ method, path, body string }{
		{http.MethodGet, availability, ""}, {http.MethodGet, requests, ""}, {http.MethodGet, detail, ""},
		{http.MethodPost, requests, submitBody}, {http.MethodPost, decide, approveBody}, {http.MethodPost, withdraw, withdrawBody},
	} {
		call(target.method, target.path, target.body, "", http.StatusUnauthorized)
		call(target.method, target.path, target.body, oauthTestAccessToken, http.StatusForbidden)
	}
	for _, query := range []string{"applicantMemberId=another", "view=mine&view=review", "view=", "status=superseded", "status=", "status=%ZZ", "limit=101", "cursor="} {
		call(http.MethodGet, requests+"?"+query, "", testToken, http.StatusBadRequest)
	}
	call(http.MethodGet, detail+"?view=review", "", testToken, http.StatusBadRequest)
	call(http.MethodGet, requests+"/invalid!", "", testToken, http.StatusBadRequest)
	for _, keys := range [][]string{nil, {""}, {"a", "b"}, {"bad!"}} {
		call(http.MethodPost, requests, submitBody, testToken, http.StatusBadRequest, keys...)
	}
	for _, bad := range []struct{ path, body string }{
		{requests, `{}`}, {requests, `{"requestedRole":"admin"}`}, {requests, `{"RequestedRole":"editor"}`},
		{requests, `{"requestedRole":"viewer","applicantMemberId":"another"}`},
		{requests, `{"requestedRole":"viewer","requestedRole":"editor"}`},
		{requests, `{"requestedRole":"viewer","reason":null}`},
		{requests, `{"requestedRole":"viewer","reason":"x\u0000"}`},
		{requests, `{"requestedRole":"viewer","reason":"` + strings.Repeat("中", 501) + `"}`},
		{decide, `{"decision":"approve"}`}, {decide, `{"decision":"approve","expectedRevision":0}`},
		{decide, `{"decision":"approve","expectedRevision":1,"grantedRole":""}`},
		{decide, `{"decision":"approve","expectedRevision":1,"grantedRole":"admin"}`},
		{decide, `{"decision":"reject","expectedRevision":1,"grantedRole":"viewer"}`},
		{withdraw, `{"expectedRevision":-1}`}, {withdraw, `{"expectedRevision":1,"applicantMemberId":"another"}`},
	} {
		call(http.MethodPost, bad.path, bad.body, testToken, http.StatusBadRequest, "key")
	}
	if data.projectID != "" {
		t.Fatal("invalid or unauthorized call reached the repository")
	}
	body := call(http.MethodGet, availability, "", testToken, http.StatusOK)
	if body != `{"projectName":"协作","member":false,"canRequest":true}` || data.projectID != "project-a" ||
		data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.actor.RequestID == "" {
		t.Fatalf("availability = %s, scope = %s %+v", body, data.projectID, data.actor)
	}
	body = call(http.MethodGet, requests, "", testToken, http.StatusOK)
	if body != `{"items":[]}` || data.query.View != "mine" || data.query.Status != "" || data.query.Limit != 50 {
		t.Fatalf("applicant list = %s, query %+v", body, data.query)
	}
	call(http.MethodGet, requests+"?view=review&limit=10&cursor=after", "", testToken, http.StatusOK)
	if data.query.View != "review" || data.query.Status != "pending" || data.query.Limit != 10 || data.query.Cursor != "after" {
		t.Fatalf("review query = %+v", data.query)
	}
	call(http.MethodPost, requests, submitBody, testToken, http.StatusCreated, "key-1")
	if data.key != "key-1" || data.submission.RequestedRole != "viewer" || data.submission.Reason != "" {
		t.Fatalf("submission = %+v, key %q", data.submission, data.key)
	}
	call(http.MethodPost, requests, `{"requestedRole":"editor","reason":" 协作 "}`, testToken, http.StatusCreated, "key-2")
	if data.submission.RequestedRole != "editor" || data.submission.Reason != "协作" {
		t.Fatalf("submission = %+v", data.submission)
	}
	body = call(http.MethodGet, detail, "", testToken, http.StatusOK)
	if data.requestID != "request-a" || data.projectID != "project-a" || !strings.Contains(body, `"revision":1`) {
		t.Fatalf("detail = %s, scope %s/%s", body, data.projectID, data.requestID)
	}
	call(http.MethodPost, decide, approveBody, testToken, http.StatusOK)
	if data.requestID != "request-a" || data.decision.Decision != "approve" || data.decision.GrantedRole != "editor" || data.decision.ExpectedRevision != 1 {
		t.Fatalf("decision = %+v", data.decision)
	}
	call(http.MethodPost, withdraw, withdrawBody, testToken, http.StatusOK)
	if data.requestID != "request-a" || data.withdrawal.ExpectedRevision != 1 {
		t.Fatalf("withdrawal = %+v", data.withdrawal)
	}
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "project_not_found"}
	if body := call(http.MethodGet, availability, "", testToken, http.StatusNotFound); !strings.Contains(body, `"code":"project_not_found"`) || strings.Contains(body, "协作") {
		t.Fatalf("hidden project = %s", body)
	}
}
