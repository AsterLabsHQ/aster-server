package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type workTimeSummaryHTTPStore struct {
	workTimeEntryHTTPStore
	input       planningbiz.WorkTimeSummaryInput
	summary     planningbiz.WorkTimeSummary
	summaryErr  error
	summaryGets int
}

func (s *workTimeSummaryHTTPStore) WorkTimeSummary(_ context.Context, subject authz.Subject, projectID, recordID string, input planningbiz.WorkTimeSummaryInput) (planningbiz.WorkTimeSummary, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	s.projectID, s.recordID, s.input = projectID, recordID, input
	s.summaryGets++
	if s.summaryErr != nil {
		return planningbiz.WorkTimeSummary{}, s.summaryErr
	}
	result := s.summary
	result.ProjectID, result.RecordID = projectID, recordID
	return result, nil
}

func TestWorkTimeSummaryTransport(t *testing.T) {
	const path = "/open/v1/projects/project-a/records/" + httpTestRecordID + "/time-entries/summary"
	data := &workTimeSummaryHTTPStore{}
	server := testServer(t, data)
	send := func(query, token string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path+query, nil)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("X-Member-Id", "other-member")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("query %q returned HTTP %d, cache %q: %s", query, response.Code, response.Header().Get("Cache-Control"), response.Body)
		}
		if code != "" && !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("query %q missing error %q: %s", query, code, response.Body)
		}
		return response
	}
	send("", "", http.StatusUnauthorized, "unauthenticated")
	send("", oauthTestAccessToken, http.StatusForbidden, "application_operation_forbidden")
	for _, query := range []string{
		"?memberId=other", "?limit=10", "?cursor=anything", "?GroupBy=member", "?groupBy=", "?nodeId=",
		"?startDate=", "?endDate=", "?groupBy=member&groupBy=work_date", "?nodeId=left&nodeId=right",
		"?startDate=2026-01-01&%73tartDate=2026-01-02", "?endDate=2026-01-01&endDate=2026-01-02",
		"?groupBy=%ZZ", "?startDate=2026-01-01;endDate=2026-01-02",
	} {
		send(query, testToken, http.StatusBadRequest, "invalid_query")
	}
	if data.summaryGets != 0 {
		t.Fatalf("unauthorized or malformed summary requests reached storage %d times", data.summaryGets)
	}

	data.summary = planningbiz.WorkTimeSummary{TotalMinutes: 235, EntryCount: 3}
	response := send("?startDate=2026-01-01", testToken, http.StatusOK, "")
	const wantDirect = `{"projectId":"project-a","recordId":"` + httpTestRecordID + `","totalMinutes":235,"entryCount":3,"groups":[]}`
	if strings.TrimSpace(response.Body.String()) != wantDirect ||
		data.input != (planningbiz.WorkTimeSummaryInput{StartDate: "2026-01-01"}) ||
		data.actor.MemberID != "member" || data.actor.TenantID != "tenant" || response.Header().Get("X-Request-ID") == "" {
		t.Fatalf("direct scope or totals mismatch: %+v, %+v, %s", data.input, data.actor, response.Body)
	}

	data.summary = planningbiz.WorkTimeSummary{
		NodeID: "review", WorkflowID: "main", WorkflowConfigRevision: 6, WorkflowEpoch: 3, TotalMinutes: 135, EntryCount: 2,
		Groups: []planningbiz.WorkTimeSummaryGroup{{MemberID: "contributor", WorkDate: "2026-01-04", TotalMinutes: 135, EntryCount: 2}},
	}
	response = send("?nodeId=review&endDate=2026-01-04&groupBy=member_date", testToken, http.StatusOK, "")
	var summary planningbiz.WorkTimeSummary
	if err := json.Unmarshal(response.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if data.input != (planningbiz.WorkTimeSummaryInput{NodeID: "review", EndDate: "2026-01-04", GroupBy: "member_date"}) ||
		summary.ProjectID != "project-a" || summary.RecordID != httpTestRecordID || summary.NodeID != "review" ||
		summary.WorkflowID != "main" || summary.WorkflowConfigRevision != 6 || summary.WorkflowEpoch != 3 ||
		len(summary.Groups) != 1 || summary.Groups[0] != data.summary.Groups[0] {
		t.Fatalf("node constraints or aggregate shape mismatch: %+v, %s", data.input, response.Body)
	}
	for _, privateField := range []string{`"id"`, `"description"`, `"minutes"`, `"createdAt"`, `"updatedAt"`, `"voidedAt"`} {
		if strings.Contains(response.Body.String(), privateField) {
			t.Fatalf("summary leaked entry field %s: %s", privateField, response.Body)
		}
	}

	for _, expected := range []*errs.Error{
		{Status: http.StatusBadRequest, Code: "invalid_work_time_summary"},
		{Status: http.StatusBadRequest, Code: "work_time_summary_group_limit"},
		{Status: http.StatusForbidden, Code: "work_time_summary_forbidden"},
	} {
		data.summaryErr = expected
		send("?groupBy=work_date", testToken, expected.Status, expected.Code)
	}
}
