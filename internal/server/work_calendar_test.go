package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestWorkCalendarAndScheduleRequestValidation(t *testing.T) {
	server := signedInTestServer(t, &testStore{})
	const calendar = "/open/v1/tenant/work-calendar"
	const taskTemplate = "/open/v1/projects/project/records/" + httpTestRecordID + "/task-templates/template"
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPut, calendar, `{"workingWeekdays":[1],"standardDailyMinutes":480}`},
		{http.MethodPut, calendar, `{"revision":0,"workingWeekdays":[1],"standardDailyMinutes":480,"canEdit":true}`},
		{http.MethodPut, calendar, `{"revision":0,"workingWeekdays":[1],"standardDailyMinutes":480,"rules":[{"date":"2026-12-05"}]}`},
		{http.MethodPut, calendar, `{"revision":0,"workingWeekdays":[1],"standardDailyMinutes":480,"rules":[{"date":"2026-12-05","working":true,"untilDate":"2026-12-08"}]}`},
		{http.MethodPut, calendar, `{"revision":0,"workingWeekdays":[1],"standardDailyMinutes":480,"rules":[{"date":"2026-12-05","working":false,"working":true}]}`},
		{http.MethodPost, calendar + ":preview", `{"startDate":"2026-12-04","endDate":"2026-12-08","calendar":null}`},
		{http.MethodPost, taskTemplate + ":preview-schedule", `{"scheduleDirection":null}`},
		{http.MethodPost, taskTemplate + ":preview-schedule", `{"scheduleDirection":"backward","expectedCalendarRevision":1}`},
		{http.MethodPost, taskTemplate + ":apply", `{"scheduleDirection":"sideways"}`},
		{http.MethodPost, taskTemplate + ":apply", `{"expectedCalendarRevision":-1}`},
		{http.MethodPost, "/open/v1/projects/project/records", `{"taskTemplate":{"expectedCalendarRevision":null}}`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("%s %s with %s returned %d: %s", tc.method, tc.path, tc.body, response.Code, response.Body)
		}
	}
}

type workCalendarHTTPStore struct {
	testStore
	current  planningbiz.TenantWorkCalendar
	update   planningbiz.TenantWorkCalendar
	preview  planningbiz.WorkCalendarPreviewInput
	updates  int
	previews int
}

func (s *workCalendarHTTPStore) TenantWorkCalendar(context.Context, authz.Subject) (planningbiz.TenantWorkCalendar, error) {
	return s.current, nil
}

func (s *workCalendarHTTPStore) UpdateTenantWorkCalendar(_ context.Context, _ authz.Subject, _ string, input planningbiz.TenantWorkCalendar) (planningbiz.TenantWorkCalendar, error) {
	s.update = input
	s.updates++
	s.current.StandardDailyMinutes = input.StandardDailyMinutes
	if limit := input.DailyWorkTimeLimitMinutes; limit != nil {
		s.current.DailyWorkTimeLimitMinutes = nil
		if *limit > 0 {
			s.current.DailyWorkTimeLimitMinutes = limit
		}
	}
	return s.current, nil
}

func (s *workCalendarHTTPStore) PreviewTenantWorkCalendar(_ context.Context, _ authz.Subject, input planningbiz.WorkCalendarPreviewInput) (planningbiz.WorkCalendarPreview, error) {
	s.preview = input
	s.previews++
	return planningbiz.WorkCalendarPreview{Days: []planningbiz.WorkCalendarDay{}}, nil
}

func (s *workCalendarHTTPStore) MemberWorkTime(_ context.Context, _ authz.Subject, memberID string) (planningbiz.MemberWorkTime, error) {
	return planningbiz.MemberWorkTime{MemberID: memberID, Absences: []planningbiz.MemberWorkTimeAbsence{}}, nil
}

func (s *workCalendarHTTPStore) ReplaceMemberWorkTime(_ context.Context, _ authz.Subject, memberID string, input planningbiz.ReplaceMemberWorkTimeInput) (planningbiz.MemberWorkTime, error) {
	return planningbiz.MemberWorkTime{
		MemberID:        memberID,
		WorkingWeekdays: input.WorkingWeekdays,
		Absences:        input.Absences,
		Revision:        input.ExpectedRevision + 1,
	}, nil
}

func TestMemberWorkTimeCredentials(t *testing.T) {
	server := testServer(t, &struct {
		workCalendarHTTPStore
		applicationHTTPTestStore
	}{})
	const path = "/open/v1/tenant/members/member/work-time"
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		body := ""
		if method == http.MethodPut {
			body = `{"expectedRevision":0,"workingWeekdays":[],"absences":[]}`
		}
		for _, tc := range []struct {
			token  string
			status int
			code   string
		}{
			{"", http.StatusUnauthorized, "unauthenticated"},
			{oauthTestAccessToken, http.StatusForbidden, "application_operation_forbidden"},
		} {
			res := serveBusinessLineRequest(server, method, path, tc.token, body)
			if res.Code != tc.status || !strings.Contains(res.Body.String(), `"code":"`+tc.code+`"`) {
				t.Errorf("%s returned %d, want %d %s", method, res.Code, tc.status, tc.code)
			}
		}
	}
}

func TestWorkCalendarStandardMinutesTransport(t *testing.T) {
	repo := &workCalendarHTTPStore{current: planningbiz.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1}, Rules: []planningbiz.WorkCalendarRule{}}}
	server := testServer(t, repo)
	const route = "/open/v1/tenant/work-calendar"
	const input = `{"revision":0,"workingWeekdays":[1]`
	for _, invalid := range []string{
		"", `,"standardDailyMinutes":null`, `,"standardDailyMinutes":0`, `,"standardDailyMinutes":-1`, `,"standardDailyMinutes":1441`,
		`,"standardDailyMinutes":true`, `,"standardDailyMinutes":"420"`, `,"standardDailyMinutes":420.5`,
		`,"StandardDailyMinutes":420`, `,"standardDailyMinutes":420,"standardDailyMinutes":480`,
	} {
		body := input + invalid + `}`
		put := serveBusinessLineRequest(server, http.MethodPut, route, testToken, body)
		preview := serveBusinessLineRequest(server, http.MethodPost, route+":preview", testToken,
			`{"startDate":"2026-01-04","endDate":"2026-01-05","calendar":`+body+`}`)
		if put.Code != http.StatusBadRequest || !strings.Contains(put.Body.String(), `"code":"invalid_json"`) ||
			preview.Code != http.StatusBadRequest || !strings.Contains(preview.Body.String(), `"code":"invalid_json"`) ||
			repo.updates != 0 || repo.previews != 0 {
			t.Fatalf("malformed standard daily minutes reached Store: PUT %d %s, preview %d %s", put.Code, put.Body, preview.Code, preview.Body)
		}
	}
	get := serveBusinessLineRequest(server, http.MethodGet, route, testToken, "")
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"standardDailyMinutes":480`) {
		t.Fatalf("GET did not serialize effective standard minutes: HTTP %d %s", get.Code, get.Body)
	}
	set := serveBusinessLineRequest(server, http.MethodPut, route, testToken, input+`,"standardDailyMinutes":420}`)
	if set.Code != http.StatusOK || repo.update.StandardDailyMinutes != 420 || !strings.Contains(set.Body.String(), `"standardDailyMinutes":420`) {
		t.Fatalf("calendar lost explicit standard minutes: HTTP %d %s", set.Code, set.Body)
	}
	preview := serveBusinessLineRequest(server, http.MethodPost, route+":preview", testToken,
		`{"startDate":"2026-01-04","endDate":"2026-01-05","calendar":`+input+`,"standardDailyMinutes":1440}}`)
	if preview.Code != http.StatusOK || repo.preview.Calendar == nil || repo.preview.Calendar.StandardDailyMinutes != 1440 {
		t.Fatalf("valid draft minutes did not reach preview: HTTP %d %s", preview.Code, preview.Body)
	}
}

func TestWorkCalendarDailyLimitTransport(t *testing.T) {
	repo := &workCalendarHTTPStore{current: planningbiz.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1}, Rules: []planningbiz.WorkCalendarRule{}}}
	server := testServer(t, repo)
	const route = "/open/v1/tenant/work-calendar"
	const input = `{"revision":0,"workingWeekdays":[1],"standardDailyMinutes":480`
	const preview = `{"startDate":"2026-01-04","endDate":"2026-01-05","calendar":`
	const field = `"dailyWorkTimeLimitMinutes"`
	for _, invalid := range []string{
		field + `:null`, field + `:-1`, field + `:1441`, field + `:true`, field + `:"420"`, field + `:420.5`,
		`"DailyWorkTimeLimitMinutes":420`, field + `:420,` + field + `:480`,
	} {
		body := input + "," + invalid + "}"
		put := serveBusinessLineRequest(server, http.MethodPut, route, testToken, body)
		proposed := serveBusinessLineRequest(server, http.MethodPost, route+":preview", testToken, preview+body+"}")
		if put.Code != http.StatusBadRequest || !strings.Contains(put.Body.String(), `"code":"invalid_json"`) ||
			proposed.Code != http.StatusBadRequest || !strings.Contains(proposed.Body.String(), `"code":"invalid_json"`) ||
			repo.updates != 0 || repo.previews != 0 {
			t.Fatalf("malformed daily limit reached Store: PUT %d %s, preview %d %s", put.Code, put.Body, proposed.Code, proposed.Body)
		}
	}
	get := serveBusinessLineRequest(server, http.MethodGet, route, testToken, "")
	if get.Code != http.StatusOK || strings.Contains(get.Body.String(), field) {
		t.Fatalf("uncapped calendar disclosed a limit: HTTP %d %s", get.Code, get.Body)
	}
	set := serveBusinessLineRequest(server, http.MethodPut, route, testToken, input+","+field+`:1440}`)
	limit := repo.update.DailyWorkTimeLimitMinutes
	if set.Code != http.StatusOK || limit == nil || *limit != 1440 || !strings.Contains(set.Body.String(), field+":1440") {
		t.Fatalf("positive daily limit did not round-trip: HTTP %d %s", set.Code, set.Body)
	}
	omitted := serveBusinessLineRequest(server, http.MethodPut, route, testToken, input+"}")
	if omitted.Code != http.StatusOK || repo.update.DailyWorkTimeLimitMinutes != nil || !strings.Contains(omitted.Body.String(), field+":1440") {
		t.Fatalf("omission must be distinguishable from explicit zero: HTTP %d %s", omitted.Code, omitted.Body)
	}
	const zero = input + "," + field + `:0}`
	proposed := serveBusinessLineRequest(server, http.MethodPost, route+":preview", testToken, preview+zero+"}")
	if proposed.Code != http.StatusOK || repo.preview.Calendar == nil || repo.preview.Calendar.DailyWorkTimeLimitMinutes == nil ||
		*repo.preview.Calendar.DailyWorkTimeLimitMinutes != 0 || repo.current.DailyWorkTimeLimitMinutes == nil {
		t.Fatalf("preview did not preserve explicit draft zero independently: HTTP %d %s", proposed.Code, proposed.Body)
	}
	cleared := serveBusinessLineRequest(server, http.MethodPut, route, testToken, zero)
	limit = repo.update.DailyWorkTimeLimitMinutes
	if cleared.Code != http.StatusOK || limit == nil || *limit != 0 || strings.Contains(cleared.Body.String(), field) {
		t.Fatalf("explicit zero did not disable and omit the limit: HTTP %d %s", cleared.Code, cleared.Body)
	}
}
