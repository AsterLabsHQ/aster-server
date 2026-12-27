package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type spaceAccessHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor         definitionbiz.Actor
	spaceID       string
	requestID     string
	key           string
	policy        definitionbiz.SpaceAccessPolicy
	updatedPolicy definitionbiz.ReplaceSpaceAccessPolicyInput
	query         definitionbiz.SpaceAccessRequestQuery
	submission    definitionbiz.SubmitSpaceAccessRequestInput
	decision      definitionbiz.DecideSpaceAccessRequestInput
	page          definitionbiz.SpaceAccessRequestPage
	request       definitionbiz.SpaceAccessRequest
	err           error
	calls         int
}

func (s *spaceAccessHTTPStore) track(actor definitionbiz.Actor, spaceID string) {
	s.calls++
	s.actor, s.spaceID = actor, spaceID
}

func (s *spaceAccessHTTPStore) SpaceAccessPolicy(_ context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceAccessPolicy, error) {
	s.track(actor, spaceID)
	return s.policy, s.err
}

func (s *spaceAccessHTTPStore) ReplaceSpaceAccessPolicy(_ context.Context, actor definitionbiz.Actor, spaceID string,
	input definitionbiz.ReplaceSpaceAccessPolicyInput,
) (definitionbiz.SpaceAccessPolicy, error) {
	s.track(actor, spaceID)
	s.updatedPolicy = input
	return s.policy, s.err
}

func (s *spaceAccessHTTPStore) SpaceAccessRequests(_ context.Context, actor definitionbiz.Actor, spaceID string,
	query definitionbiz.SpaceAccessRequestQuery,
) (definitionbiz.SpaceAccessRequestPage, error) {
	s.track(actor, spaceID)
	s.query = query
	return s.page, s.err
}

func (s *spaceAccessHTTPStore) SpaceAccessAvailability(_ context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceAccessAvailability, error) {
	s.track(actor, spaceID)
	return definitionbiz.SpaceAccessAvailability{SpaceName: "Space", CanRequest: true}, s.err
}

func (s *spaceAccessHTTPStore) SpaceAccessRequestDetail(_ context.Context, actor definitionbiz.Actor, spaceID, requestID string) (definitionbiz.SpaceAccessRequest, error) {
	s.track(actor, spaceID)
	s.requestID = requestID
	return s.request, s.err
}

func (s *spaceAccessHTTPStore) SubmitSpaceAccessRequest(_ context.Context, actor definitionbiz.Actor, spaceID, key string,
	input definitionbiz.SubmitSpaceAccessRequestInput,
) (definitionbiz.SpaceAccessRequest, error) {
	s.track(actor, spaceID)
	s.key, s.submission = key, input
	return s.request, s.err
}

func (s *spaceAccessHTTPStore) DecideSpaceAccessRequest(_ context.Context, actor definitionbiz.Actor, spaceID, requestID string,
	input definitionbiz.DecideSpaceAccessRequestInput,
) (definitionbiz.SpaceAccessRequest, error) {
	s.track(actor, spaceID)
	s.requestID, s.decision = requestID, input
	return s.request, s.err
}

func TestSpaceAccessTransport(t *testing.T) {
	const spacePath = "/open/v1/spaces/space-a"
	const policyPath = spacePath + "/access-policy"
	const availabilityPath = spacePath + "/access-availability"
	const requestPath = spacePath + "/access-requests"
	const detailPath = requestPath + "/request-a"
	const decidePath = detailPath + ":decide"
	const emptyPolicy = `{"expectedRevision":1,"approverMemberIds":[]}`
	const replacePolicy = `{"expectedRevision":2,"approverMemberIds":["member","another"]}`
	const submitBody = `{"reason":"协作","replacesRequestId":"prior-a"}`
	const decisionBody = `{"decision":"approve"}`
	data := &spaceAccessHTTPStore{policy: definitionbiz.SpaceAccessPolicy{Revision: 1, ApproverMemberIDs: []string{}}}
	server := testServer(t, data)
	request := func(method, path, token, body string, keys ...string) *httptest.ResponseRecorder {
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
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s omitted no-store: %d %s", method, path, res.Code, res.Body)
		}
		return res
	}
	assertError := func(res *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if res.Code != status || !strings.Contains(res.Body.String(), `"`+code+`"`) {
			t.Fatalf("expected %d %s, got %d %s", status, code, res.Code, res.Body)
		}
	}
	for _, target := range []struct{ method, path, body string }{
		{http.MethodGet, availabilityPath, ""}, {http.MethodGet, policyPath, ""}, {http.MethodPut, policyPath, emptyPolicy},
		{http.MethodGet, requestPath, ""}, {http.MethodPost, requestPath, submitBody},
		{http.MethodGet, detailPath, ""}, {http.MethodPost, decidePath, decisionBody},
	} {
		assertError(request(target.method, target.path, "", target.body), http.StatusUnauthorized, "unauthenticated")
		assertError(request(target.method, target.path, oauthTestAccessToken, target.body), http.StatusForbidden, "application_operation_forbidden")
	}
	for _, bad := range []struct{ body, code string }{
		{`{}`, "invalid_json"},
		{`{"approverMemberIds":[]}`, "invalid_json"},
		{`{"expectedRevision":0}`, "invalid_json"},
		{`{"expectedRevision":null,"approverMemberIds":[]}`, "invalid_json"},
		{`{"expectedRevision":0,"approverMemberIds":null}`, "invalid_json"},
		{`{"ExpectedRevision":0,"approverMemberIds":[]}`, "invalid_json"},
		{`{"expectedRevision":0,"expectedRevision":1,"approverMemberIds":[]}`, "invalid_json"},
		{`{"expectedRevision":0,"approverMemberIds":[],"unknown":true}`, "invalid_json"},
		{`{"expectedRevision":0,"approverMemberIds":[]}`, "invalid_space_access_policy"},
		{`{"expectedRevision":-1,"approverMemberIds":[]}`, "invalid_space_access_policy"},
		{`{"expectedRevision":1,"approverMemberIds":[null]}`, "invalid_space_access_policy"},
		{`{"expectedRevision":1,"approverMemberIds":["member","member"]}`, "invalid_space_access_policy"},
	} {
		assertError(request(http.MethodPut, policyPath, testToken, bad.body), http.StatusBadRequest, bad.code)
	}
	for _, bad := range []struct{ query, code string }{
		{"applicantMemberId=another", "invalid_query"},
		{"view=mine&view=review", "invalid_query"},
		{"status=pending&status=approved", "invalid_query"},
		{"cursor=a&cursor=b", "invalid_query"},
		{"limit=1&limit=2", "invalid_query"},
		{"status=%ZZ", "invalid_query"},
		{"limit=101", "invalid_limit"},
		{"cursor=", "invalid_cursor"},
		{"cursor=" + strings.Repeat("x", 513), "invalid_query"},
		{"view=", "invalid_space_access_request_filter"},
		{"view=public", "invalid_space_access_request_filter"},
		{"status=", "invalid_space_access_request_filter"},
		{"status=denied", "invalid_space_access_request_filter"},
	} {
		assertError(request(http.MethodGet, requestPath+"?"+bad.query, testToken, ""), http.StatusBadRequest, bad.code)
	}
	for _, keys := range [][]string{nil, {""}, {"a!", "b"}, {"a,b"}, {strings.Repeat("k", 129)}} {
		assertError(request(http.MethodPost, requestPath, testToken, submitBody, keys...), http.StatusBadRequest, "invalid_idempotency_key")
	}
	for _, bad := range []struct{ body, code string }{
		{`{}`, "invalid_json"},
		{`{"Reason":"协作"}`, "invalid_json"},
		{`{"reason":null}`, "invalid_json"},
		{`{"reason":"协作","replacesRequestId":null}`, "invalid_json"},
		{`{"reason":"协作","applicantMemberId":"someone"}`, "invalid_json"},
		{`{"reason":"协作","reason":"其他"}`, "invalid_json"},
		{`{"reason":"    "}`, "invalid_space_access_request"},
		{`{"reason":"x\u0000"}`, "invalid_space_access_request"},
		{`{"reason":"` + strings.Repeat("协", 501) + `"}`, "invalid_space_access_request"},
		{`{"reason":"协作","replacesRequestId":""}`, "invalid_space_access_request"},
	} {
		assertError(request(http.MethodPost, requestPath, testToken, bad.body, "req-key"), http.StatusBadRequest, bad.code)
	}
	assertError(request(http.MethodPost, decidePath, testToken, `{"decision":null}`), http.StatusBadRequest, "invalid_json")
	assertError(request(http.MethodPost, decidePath, testToken, `{"decision":"approved"}`), http.StatusBadRequest, "invalid_space_access_request_decision")
	assertError(request(http.MethodPost, requestPath+"/invalid!:decide", testToken, decisionBody), http.StatusBadRequest, "invalid_path")
	assertError(request(http.MethodGet, detailPath+"?view=review", testToken, ""), http.StatusBadRequest, "invalid_query")
	assertError(request(http.MethodGet, requestPath+"/invalid!", testToken, ""), http.StatusBadRequest, "invalid_path")
	if data.calls != 0 {
		t.Fatalf("malformed or unauthorized requests reached Store: %d", data.calls)
	}

	if res := request(http.MethodGet, availabilityPath, testToken, ""); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"spaceName":"Space","member":false,"canRequest":true}` {
		t.Fatalf("availability: %d %s", res.Code, res.Body.String())
	}
	res := request(http.MethodGet, policyPath, testToken, "")
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"revision":1,"approverMemberIds":[]}` ||
		data.spaceID != "space-a" || data.actor.MemberID() != "member" || data.actor.RequestID == "" {
		t.Fatalf("policy did not preserve revision, emptiness, or scope: %d %s", res.Code, res.Body)
	}
	res = request(http.MethodPut, policyPath, testToken, emptyPolicy)
	if res.Code != http.StatusOK || data.updatedPolicy.ExpectedRevision != 1 || data.updatedPolicy.ApproverMemberIDs == nil ||
		len(data.updatedPolicy.ApproverMemberIDs) != 0 {
		t.Fatalf("explicit empty approver list was not propagated: %+v %d %s", data.updatedPolicy, res.Code, res.Body)
	}
	data.policy = definitionbiz.SpaceAccessPolicy{Revision: 3, ApproverMemberIDs: []string{"member", "another"}}
	res = request(http.MethodPut, policyPath, testToken, replacePolicy)
	if res.Code != http.StatusOK || data.updatedPolicy.ExpectedRevision != 2 ||
		!slices.Equal(data.updatedPolicy.ApproverMemberIDs, data.policy.ApproverMemberIDs) {
		t.Fatalf("policy CAS token or approvers were not propagated: %+v %d %s", data.updatedPolicy, res.Code, res.Body)
	}
	data.err = &errs.Error{Status: http.StatusConflict, Code: "stale_space_access_policy_revision"}
	assertError(request(http.MethodPut, policyPath, testToken, replacePolicy), http.StatusConflict, "stale_space_access_policy_revision")
	data.err = &errs.Error{Status: http.StatusForbidden, Code: "space_admin_required"}
	assertError(request(http.MethodGet, policyPath, testToken, ""), http.StatusForbidden, "space_admin_required")
	data.err = nil
	res = request(http.MethodGet, requestPath, testToken, "")
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` ||
		data.query.View != "mine" || data.query.Status != "" || data.query.Limit != 50 {
		t.Fatalf("default applicant view changed: %+v %d %s", data.query, res.Code, res.Body)
	}
	res = request(http.MethodGet, requestPath+"?view=review", testToken, "")
	if res.Code != http.StatusOK || data.query.View != "review" || data.query.Status != "pending" {
		t.Fatalf("default review status changed: %+v %d %s", data.query, res.Code, res.Body)
	}
	data.page.NextCursor = "next-page"
	res = request(http.MethodGet, requestPath+"?view=mine&status=superseded&cursor=previous&limit=100", testToken, "")
	if res.Code != http.StatusOK || data.query.Status != "superseded" || data.query.Cursor != "previous" || data.query.Limit != 100 ||
		!strings.Contains(res.Body.String(), `"nextCursor":"next-page"`) {
		t.Fatalf("pagination and filtered policy were not forwarded: %+v %d %s", data.query, res.Code, res.Body)
	}
	data.err = &errs.Error{Status: http.StatusForbidden, Code: "space_access_request_review_forbidden"}
	assertError(request(http.MethodGet, requestPath+"?view=review", testToken, ""), http.StatusForbidden, "space_access_request_review_forbidden")
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "space_access_request_unavailable"}
	assertError(request(http.MethodPost, requestPath, testToken, submitBody, "retry"), http.StatusNotFound, "space_access_request_unavailable")
	data.err = nil

	createdAt := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	data.request = definitionbiz.SpaceAccessRequest{ID: "request-a", ApplicantMemberID: "member", Reason: "协作",
		Status: "pending", CreatedAt: createdAt, ReplacesRequestID: "prior-a"}
	res = request(http.MethodGet, detailPath, testToken, "")
	if res.Code != http.StatusOK || data.spaceID != "space-a" || data.requestID != "request-a" ||
		!strings.Contains(res.Body.String(), `"reason":"协作"`) {
		t.Fatalf("exact request detail did not use both scoped identifiers: %+v %d %s", data, res.Code, res.Body)
	}
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "space_access_request_not_found"}
	assertError(request(http.MethodGet, detailPath, testToken, ""), http.StatusNotFound, "space_access_request_not_found")
	data.err = nil
	for index, body := range []string{`{"reason":"  协作  ","replacesRequestId":"prior-a"}`, submitBody} {
		res = request(http.MethodPost, requestPath, testToken, body, "client.retry-1")
		var created definitionbiz.SpaceAccessRequest
		if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusCreated || created.ID != "request-a" || created.ApplicantMemberID != "member" ||
			created.ReplacesRequestID != "prior-a" || !created.CreatedAt.Equal(createdAt) ||
			data.key != "client.retry-1" || data.submission.Reason != "协作" || data.submission.ReplacesRequestID != "prior-a" {
			t.Fatalf("submission %d lost identity, status or idempotency data: %+v %d %s", index, data.submission, res.Code, res.Body)
		}
	}
	data.request.Status = "approved"
	data.request.DecidedByMemberID = "reviewer"
	data.request.DecidedAt = &createdAt
	res = request(http.MethodPost, decidePath, testToken, decisionBody)
	if res.Code != http.StatusOK || data.requestID != "request-a" || data.decision.Decision != "approve" ||
		!strings.Contains(res.Body.String(), `"decidedByMemberId":"reviewer"`) {
		t.Fatalf("decision did not use the scoped path or response: %+v %d %s", data.decision, res.Code, res.Body)
	}
	data.err = &errs.Error{Status: http.StatusNotFound, Code: "space_access_request_not_found"}
	assertError(request(http.MethodPost, decidePath, testToken, decisionBody), http.StatusNotFound, "space_access_request_not_found")
}
