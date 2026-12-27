package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type myWorkTimeHTTPStore struct {
	workTimeEntryHTTPStore
	input    planningbiz.WorkTimeEntryListInput
	overview planningbiz.MyWorkTimeOverview
	err      error
	calls    int
}

func (s *myWorkTimeHTTPStore) MyWorkTime(_ context.Context, subject authz.Subject, input planningbiz.WorkTimeEntryListInput) (planningbiz.MyWorkTimeOverview, error) {
	s.actor = testworld.Actor{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	s.input = input
	s.calls++
	return s.overview, s.err
}

func TestMyWorkTimeTransport(t *testing.T) {
	data := &myWorkTimeHTTPStore{}
	server := testServer(t, data)
	const path = "/open/v1/my-work/time-entries"
	const dateRange = "?startDate=2026-01-04&endDate=2026-01-05"
	send := func(query, token string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path+query, nil)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("X-Member-ID", "other")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("query %q returned HTTP %d, cache %q: %s", query, response.Code, response.Header().Get("Cache-Control"), response.Body)
		}
		if code != "" && !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("query %q did not return %s: %s", query, code, response.Body)
		}
		return response
	}
	send(dateRange, "", http.StatusUnauthorized, "unauthenticated")
	send(dateRange, oauthTestAccessToken, http.StatusForbidden, "application_operation_forbidden")
	for _, query := range []string{"", "?startDate=2026-01-04", "?endDate=2026-01-05"} {
		send(query, testToken, http.StatusBadRequest, "invalid_my_work_time_range")
	}
	for _, extra := range []string{"&memberId=other", "&projectId=other", "&StartDate=2026-01-04",
		"&%73tartDate=2026-01-01", "&endDate=2026-01-02", "&cursor=", "&cursor=%GG",
		"&cursor=one&cursor=two", "&cursor=" + strings.Repeat("x", 513), "&limit=1&limit=2"} {
		send(dateRange+extra, testToken, http.StatusBadRequest, "invalid_query")
	}
	send("?startDate=&endDate=2026-01-05", testToken, http.StatusBadRequest, "invalid_query")
	send(dateRange+"&limit=101", testToken, http.StatusBadRequest, "invalid_limit")
	if data.calls != 0 {
		t.Fatalf("unauthorized or malformed overview reached Store %d times", data.calls)
	}
	data.err = &errs.Error{Code: "invalid_my_work_time_range", Status: http.StatusBadRequest}
	send("?startDate=2026-02-30&endDate=2026-03-01", testToken, http.StatusBadRequest, "invalid_my_work_time_range")
	if data.input.StartDate != "2026-02-30" {
		t.Fatalf("date validation was masked before reaching Store: %+v", data.input)
	}
	data.err = nil

	percent, emptyWorkingDay := "18.75", "0"
	now := time.Date(2026, time.January, 4, 12, 0, 0, 0, time.UTC)
	data.overview = planningbiz.MyWorkTimeOverview{
		StartDate: "2026-01-04", EndDate: "2026-01-05", StandardDailyMinutes: 480,
		TotalActualMinutes: 90, TotalStandardMinutes: 480, EntryCount: 2, SaturationPercent: &percent, NextCursor: "opaque-page",
		Days: []planningbiz.MyWorkTimeDay{
			{WorkDate: "2026-01-04", ActualMinutes: 90, EntryCount: 2},
			{WorkDate: "2026-01-05", Working: true, StandardMinutes: 480, SaturationPercent: &emptyWorkingDay},
		},
		Items: []planningbiz.MyWorkTimeEntry{{
			WorkTimeEntry: planningbiz.WorkTimeEntry{ID: testWorkTimeEntryID, ProjectID: "project-a", RecordID: "record-a", MemberID: "member",
				NodeID: "review", NodeAttempt: 2, WorkflowID: "work", WorkflowConfigRevision: 7, WorkDate: "2026-01-04",
				Minutes: 45, Description: "My own note", Revision: 1, CreatedAt: now, UpdatedAt: now},
			SpaceID: "studio", ProjectName: "Artwork", RecordTitle: "Archived artwork", DisplayCode: "ART-42",
		}},
	}
	first := send(dateRange, testToken, http.StatusOK, "")
	var overview planningbiz.MyWorkTimeOverview
	if err := json.Unmarshal(first.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if data.input.Limit != 50 || data.actor.TenantID != "tenant" || data.actor.MemberID != "member" ||
		first.Header().Get("X-Request-ID") == "" || overview.NextCursor != "opaque-page" ||
		overview.TotalActualMinutes != 90 || overview.TotalStandardMinutes != 480 || overview.EntryCount != 2 ||
		overview.SaturationPercent == nil || *overview.SaturationPercent != "18.75" || len(overview.Days) != 2 ||
		overview.Days[0].Working || overview.Days[0].ActualMinutes != 90 || overview.Days[0].SaturationPercent != nil ||
		overview.Days[1].SaturationPercent == nil || *overview.Days[1].SaturationPercent != "0" || len(overview.Items) != 1 ||
		overview.Items[0].NodeAttempt != 2 || overview.Items[0].ProjectName != "Artwork" || overview.Items[0].RecordTitle != "Archived artwork" ||
		overview.Items[0].SpaceID != "studio" || overview.Items[0].DisplayCode != "ART-42" ||
		overview.Items[0].Description != "My own note" || !strings.Contains(first.Body.String(), `"calendarRevision":0`) {
		t.Fatalf("overview lost scope, rollups, calendar provenance or flat entry fields: %s", first.Body)
	}
	if strings.Contains(first.Body.String(), `"dailyWorkTimeLimitMinutes"`) {
		t.Fatalf("uncapped overview should omit the limit: %s", first.Body)
	}
	data.overview.Items[0].DisplayCode = ""
	unnumbered := send(dateRange, testToken, http.StatusOK, "")
	if strings.Contains(unnumbered.Body.String(), `"displayCode"`) || !strings.Contains(unnumbered.Body.String(), `"spaceId":"studio"`) {
		t.Fatalf("unnumbered item lost its space or returned a code: %s", unnumbered.Body)
	}
	data.overview.CalendarRevision = 3
	dailyLimit := 600
	data.overview.DailyWorkTimeLimitMinutes = &dailyLimit
	data.overview.Items, data.overview.NextCursor = nil, ""
	last := send(dateRange+"&limit=3&cursor=opaque-page", testToken, http.StatusOK, "")
	if data.input.Limit != 3 || data.input.Cursor != "opaque-page" ||
		!strings.Contains(last.Body.String(), `"items":[]`) || !strings.Contains(last.Body.String(), `"totalActualMinutes":90`) ||
		!strings.Contains(last.Body.String(), `"dailyWorkTimeLimitMinutes":600`) ||
		!strings.Contains(last.Body.String(), `"calendarRevision":3`) || strings.Contains(last.Body.String(), `"nextCursor"`) {
		t.Fatalf("continuation did not preserve range totals and current provenance: %s", last.Body)
	}
}
