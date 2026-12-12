package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/tools/testworld"
)

type workTimeEntryHTTPStore struct {
	testStore
	actor      testworld.Actor
	projectID  string
	recordID   string
	key        string
	list       domainplanning.WorkTimeEntryListInput
	listError  error
	limitError error
	create     domainplanning.CreateWorkTimeEntryInput
	update     *domainplanning.UpdateWorkTimeEntryInput
	entry      domainplanning.WorkTimeEntry
	receipt    domainplanning.WorkTimeEntry
	voidChecks int
}

const testWorkTimeEntryID = "018dd52a-7628-71dd-9000-aaaa00000001"

func (s *workTimeEntryHTTPStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func (s *workTimeEntryHTTPStore) MyWorkTime(context.Context, authz.Subject, domainplanning.WorkTimeEntryListInput) (domainplanning.MyWorkTimeOverview, error) {
	return domainplanning.MyWorkTimeOverview{}, nil
}

func (s *workTimeEntryHTTPStore) WorkTimeSummary(context.Context, authz.Subject, string, string, domainplanning.WorkTimeSummaryInput) (domainplanning.WorkTimeSummary, error) {
	return domainplanning.WorkTimeSummary{}, nil
}

func (s *workTimeEntryHTTPStore) ListWorkTimeEntries(_ context.Context, subject authz.Subject, projectID, recordID string, input domainplanning.WorkTimeEntryListInput) (domainplanning.WorkTimeEntryPage, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	s.projectID, s.recordID, s.list = projectID, recordID, input
	if s.listError != nil {
		return domainplanning.WorkTimeEntryPage{}, s.listError
	}
	if s.entry.ID == "" || s.entry.VoidedAt != nil {
		return domainplanning.WorkTimeEntryPage{}, nil
	}
	return domainplanning.WorkTimeEntryPage{Items: []domainplanning.WorkTimeEntry{s.entry}, NextCursor: "next-page"}, nil
}

func (s *workTimeEntryHTTPStore) CreateWorkTimeEntry(_ context.Context, subject authz.Subject, requestID, projectID, recordID string, input domainplanning.CreateWorkTimeEntryInput, key string) (domainplanning.WorkTimeEntry, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
	s.projectID, s.recordID = projectID, recordID
	if s.limitError != nil {
		return domainplanning.WorkTimeEntry{}, s.limitError
	}
	if s.receipt.ID != "" && s.key == key {
		if s.create != input {
			return domainplanning.WorkTimeEntry{}, &errs.Error{Code: "idempotency_conflict", Status: http.StatusConflict}
		}
		return s.receipt, nil
	}
	s.create, s.key = input, key
	now := time.Date(2024, 2, 29, 8, 0, 0, 0, time.UTC)
	s.entry = domainplanning.WorkTimeEntry{
		ID: testWorkTimeEntryID, ProjectID: projectID, RecordID: recordID, MemberID: subject.MemberID(),
		NodeID: input.NodeID, WorkflowID: "delivery-flow", WorkflowConfigRevision: 6, WorkflowEpoch: 3,
		WorkDate: input.WorkDate, Minutes: input.Minutes, Description: input.Description,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if input.NodeID != "" {
		s.entry.NodeAttempt = 2
	}
	s.receipt = s.entry
	return s.entry, nil
}

func (s *workTimeEntryHTTPStore) UpdateWorkTimeEntry(_ context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, input domainplanning.UpdateWorkTimeEntryInput) (domainplanning.WorkTimeEntry, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
	s.projectID, s.recordID, s.update = projectID, recordID, &input
	if s.limitError != nil {
		return domainplanning.WorkTimeEntry{}, s.limitError
	}
	if entryID != s.entry.ID {
		return domainplanning.WorkTimeEntry{}, &errs.Error{Code: "work_time_entry_not_found", Status: http.StatusNotFound}
	}
	if input.Revision != s.entry.Revision {
		return domainplanning.WorkTimeEntry{}, &errs.Error{Code: "stale_work_time_entry_revision", Status: http.StatusConflict}
	}
	s.entry.WorkDate, s.entry.Minutes, s.entry.Description = input.WorkDate, input.Minutes, input.Description
	s.entry.Revision++
	s.entry.UpdatedAt = s.entry.UpdatedAt.Add(time.Minute)
	return s.entry, nil
}

func (s *workTimeEntryHTTPStore) VoidWorkTimeEntry(_ context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64) (domainplanning.WorkTimeEntry, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID}
	s.projectID, s.recordID = projectID, recordID
	s.voidChecks++
	if entryID != s.entry.ID {
		return domainplanning.WorkTimeEntry{}, &errs.Error{Code: "work_time_entry_not_found", Status: http.StatusNotFound}
	}
	if revision != s.entry.Revision {
		return domainplanning.WorkTimeEntry{}, &errs.Error{Code: "stale_work_time_entry_revision", Status: http.StatusConflict}
	}
	s.entry.Revision++
	s.entry.UpdatedAt = s.entry.UpdatedAt.Add(time.Minute)
	s.entry.VoidedAt = &s.entry.UpdatedAt
	return s.entry, nil
}

func TestWorkTimeEntryTransport(t *testing.T) {
	data := &workTimeEntryHTTPStore{}
	server := testServer(t, data)
	const entries = "/open/v1/projects/project-a/records/" + httpTestRecordID + "/time-entries"
	const target = entries + "/" + testWorkTimeEntryID
	const entryBody = `{"nodeId":"test-node","workDate":"2024-02-29","minutes":1440,"description":"实施回归"}`
	const updateBody = `{"revision":1,"workDate":"2024-03-01","minutes":1}`
	send := func(method, path, body, token string, expected int, keys ...string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("X-Member-Id", "other-member")
		for _, key := range keys {
			request.Header.Add("Idempotency-Key", key)
		}
		result := httptest.NewRecorder()
		server.ServeHTTP(result, request)
		if result.Code != expected || result.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned HTTP %d, cache %q: %s", method, path, result.Code, result.Header().Get("Cache-Control"), result.Body)
		}
		return result
	}
	send(http.MethodGet, entries, "", "", http.StatusUnauthorized)
	send(http.MethodGet, entries, "", oauthTestAccessToken, http.StatusForbidden)
	send(http.MethodPost, entries, entryBody, oauthTestAccessToken, http.StatusForbidden, "record-day-a")
	send(http.MethodPut, target, updateBody, oauthTestAccessToken, http.StatusForbidden)
	send(http.MethodDelete, target+"?revision=1", "", oauthTestAccessToken, http.StatusForbidden)
	for _, query := range []string{"?memberId=other", "?cursor=", "?startDate=", "?startDate=1&startDate=2", "?limit=2&limit=3", "?limit=101", "?cursor=" + strings.Repeat("x", 513)} {
		send(http.MethodGet, entries+query, "", testToken, http.StatusBadRequest)
	}
	if data.actor.MemberID != "" {
		t.Fatal("unauthorized or malformed list request reached storage")
	}
	page := send(http.MethodGet, entries, "", testToken, http.StatusOK)
	if !strings.Contains(page.Body.String(), `"items":[]`) || data.list.Limit != 50 || data.actor.MemberID != "member" || data.projectID != "project-a" || data.recordID != httpTestRecordID {
		t.Fatalf("list did not preserve scope or default pagination: %+v %s", data.list, page.Body)
	}
	data.listError = &errs.Error{Code: "invalid_work_time_entry", Status: http.StatusBadRequest}
	badDates := send(http.MethodGet, entries+"?startDate=2024-03-01&endDate=2024-02-29", "", testToken, http.StatusBadRequest)
	if !strings.Contains(badDates.Body.String(), `"invalid_work_time_entry"`) {
		t.Fatalf("list did not return the Store's chronological validation error: %s", badDates.Body)
	}
	data.listError = nil
	for _, keys := range [][]string{nil, {"bad key"}, {"key-one", "key-two"}} {
		rejected := send(http.MethodPost, entries, entryBody, testToken, http.StatusBadRequest, keys...)
		if !strings.Contains(rejected.Body.String(), `"invalid_idempotency_key"`) {
			t.Fatalf("expected a required idempotency key error: %s", rejected.Body)
		}
	}
	for _, body := range []string{
		`{"workDate":"2024-02-29"}`, `{"minutes":1}`, `{"workDate":"2024-02-29","minutes":1.5}`, `{"workDate":"2024-02-29","minutes":"1"}`,
		`{"workDate":null,"minutes":1}`, `{"workDate":"2024-02-29","minutes":null}`, `{"workDate":"2024-02-29","minutes":1,"description":null}`,
		`{"workDate":"2024-02-29","minutes":1,"nodeId":""}`, `{"workDate":"2024-02-29","minutes":1,"nodeId":null}`,
		`{"workDate":"2024-02-29","minutes":1,"nodeId":"test-node","nodeAttempt":2}`,
		`{"workDate":"2024-02-29","minutes":1,"memberId":"other"}`, `{"workDate":"2024-02-29","minutes":1,"revision":1}`,
		`{"workDate":"2024-02-29","minutes":1,"Minutes":2}`,
	} {
		send(http.MethodPost, entries, body, testToken, http.StatusBadRequest, "record-day-a")
	}
	if data.receipt.ID != "" {
		t.Fatal("malformed create reached storage")
	}
	created := send(http.MethodPost, entries, entryBody, testToken, http.StatusCreated, "record-day-a")
	for _, want := range []string{`"memberId":"member"`, `"recordId":"` + httpTestRecordID + `"`, `"nodeId":"test-node"`, `"nodeAttempt":2`, `"workflowConfigRevision":6`, `"workflowEpoch":3`, `"workDate":"2024-02-29"`, `"minutes":1440`, `"description":"实施回归"`} {
		if !strings.Contains(created.Body.String(), want) {
			t.Fatalf("accepted entry did not preserve %s: %s", want, created.Body)
		}
	}
	page = send(http.MethodGet, entries+"?startDate=2024-02-29&endDate=2024-03-03&limit=2&cursor=anchor", "", testToken, http.StatusOK)
	if data.list.StartDate != "2024-02-29" || data.list.EndDate != "2024-03-03" || data.list.Cursor != "anchor" || data.list.Limit != 2 || !strings.Contains(page.Body.String(), `"nextCursor":"next-page"`) {
		t.Fatalf("work date filter or continuation cursor changed: %+v %s", data.list, page.Body)
	}
	for _, body := range []string{
		`{"revision":null,"workDate":"2024-03-01","minutes":1}`,
		`{"revision":1,"workDate":"2024-03-01","minutes":1,"description":null}`,
		`{"revision":1,"workDate":"2024-03-01","minutes":1,"nodeId":"other-node"}`,
		`{"revision":1,"workDate":"2024-03-01","minutes":1,"nodeAttempt":3}`,
		`{"revision":1,"workDate":"2024-03-01","minutes":1,"workflowId":"other-flow"}`,
	} {
		send(http.MethodPut, target, body, testToken, http.StatusBadRequest)
	}
	missingRevision := send(http.MethodPut, target, `{"workDate":"2024-03-01","minutes":1}`, testToken, http.StatusBadRequest)
	if !strings.Contains(missingRevision.Body.String(), `"invalid_revision"`) || data.update != nil {
		t.Fatalf("an invalid revision reached storage or lost its error: %s", missingRevision.Body)
	}
	send(http.MethodPut, entries+"/018dd52a-7628-71dd-9000-aaaa00000002", updateBody, testToken, http.StatusNotFound)
	updated := send(http.MethodPut, target, updateBody, testToken, http.StatusOK)
	if data.update.Description != "" || !strings.Contains(updated.Body.String(), `"revision":2`) || strings.Contains(updated.Body.String(), `"description"`) ||
		!strings.Contains(updated.Body.String(), `"nodeId":"test-node"`) || !strings.Contains(updated.Body.String(), `"nodeAttempt":2`) {
		t.Fatalf("replacement lost its revision, left the description, or changed the node pin: %s", updated.Body)
	}
	send(http.MethodPut, target, updateBody, testToken, http.StatusConflict)
	for _, path := range []string{target, target + "?revision=0", target + "?revision=2&revision=3", target + "?revision=2&memberId=other"} {
		send(http.MethodDelete, path, "", testToken, http.StatusBadRequest)
	}
	if data.voidChecks != 0 {
		t.Fatal("malformed void reached storage")
	}
	send(http.MethodDelete, target+"?revision=1", "", testToken, http.StatusConflict)
	deleted := send(http.MethodDelete, target+"?revision=2", "", testToken, http.StatusOK)
	if !strings.Contains(deleted.Body.String(), `"voidedAt":"2024-02-29T08:02:00Z"`) || !strings.Contains(deleted.Body.String(), `"revision":3`) {
		t.Fatalf("void did not return time and revision: %s", deleted.Body)
	}
	empty := send(http.MethodGet, entries, "", testToken, http.StatusOK)
	if !strings.Contains(empty.Body.String(), `"items":[]`) {
		t.Fatalf("voided entry remained in the daily listing: %s", empty.Body)
	}
	replayed := send(http.MethodPost, entries, entryBody, testToken, http.StatusCreated, "record-day-a")
	if replayed.Body.String() != created.Body.String() {
		t.Fatalf("retry reported a modified entry instead of the original receipt: %s", replayed.Body)
	}
	send(http.MethodPost, entries, strings.Replace(entryBody, "1440", "10", 1), testToken, http.StatusConflict, "record-day-a")
}

func TestWorkTimeDailyLimitTransport(t *testing.T) {
	const code = "work_time_daily_limit_exceeded"
	const message = "The configured daily work-time limit would be exceeded."
	const path = "/open/v1/projects/project-a/records/" + httpTestRecordID + "/time-entries"
	repo := &workTimeEntryHTTPStore{limitError: &errs.Error{
		Code: code, Status: http.StatusConflict, Message: message,
	}}
	server := testServer(t, repo)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, path, `{"workDate":"2026-01-04","minutes":60}`},
		{http.MethodPut, path + "/" + testWorkTimeEntryID, `{"revision":1,"workDate":"2026-01-04","minutes":60}`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Authorization", "Bearer "+testToken)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", "daily-limit-test")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		var payload map[string]string
		err := json.Unmarshal(response.Body.Bytes(), &payload)
		if err != nil || response.Code != http.StatusConflict || response.Header().Get("Cache-Control") != "no-store" ||
			len(payload) != 3 || payload["code"] != code || payload["message"] != message ||
			payload["requestId"] == "" || payload["requestId"] != response.Header().Get("X-Request-ID") {
			t.Fatalf("%s did not return the opaque daily limit conflict: HTTP %d %s", tc.method, response.Code, response.Body)
		}
	}
}
