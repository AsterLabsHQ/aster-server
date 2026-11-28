package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

type recordPlanScheduleScopeTestStore struct {
	testStore
	actor         store.Principal
	project, root string
	scope         store.RecordPlanScheduleScope
	err           error
	calls         int
}

func (s *recordPlanScheduleScopeTestStore) DiscoverRecordPlanScheduleScope(_ context.Context, actor store.Principal, projectID, rootID string) (store.RecordPlanScheduleScope, error) {
	s.actor, s.project, s.root = actor, projectID, rootID
	s.calls++
	return s.scope, s.err
}

func (s *recordPlanScheduleScopeTestStore) ResolveApplicationToken(ctx context.Context, token string) (store.Principal, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func TestRecordPlanScheduleScopeHTTP(t *testing.T) {
	data := &recordPlanScheduleScopeTestStore{scope: store.RecordPlanScheduleScope{
		Mode:             "joint",
		CalendarRevision: 3,
		Plans: []store.RecordPlanScheduleScopePlan{
			{CrossProjectPlanReference: store.CrossProjectPlanReference{ProjectID: "peer", RecordID: httpTestPeerRecordID}, RecordRevision: 6, PlanRevision: 2, ActivityCount: 4},
			{CrossProjectPlanReference: store.CrossProjectPlanReference{ProjectID: "project", RecordID: httpTestRecordID}, RecordRevision: 5, PlanRevision: 0, ActivityCount: 1},
		},
	}}
	server := testServer(t, data, false)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/schedule-scope"
	request := func(target, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	for _, tc := range []struct {
		target, token, code string
		status              int
	}{
		{path, "", "unauthenticated", http.StatusUnauthorized},
		{path + "?cursor=x", testToken, "invalid_query", http.StatusBadRequest},
		{path + "?projectId=%ZZ", testToken, "invalid_query", http.StatusBadRequest},
		{strings.Replace(path, "/"+httpTestRecordID+"/", "/root!/", 1), testToken, "invalid_path", http.StatusBadRequest},
	} {
		response := request(tc.target, tc.token)
		if response.Code != tc.status || data.calls != 0 || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("unexpected request rejection for %s: %d %s", tc.target, response.Code, response.Body)
		}
	}

	response := request(path, testToken)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || data.calls != 1 ||
		data.actor.TenantID != "tenant" || data.actor.MemberID != "member" || data.project != "project" || data.root != httpTestRecordID {
		t.Fatalf("unexpected member scope response %d: %s", response.Code, response.Body)
	}
	const expected = `{"mode":"joint","calendarRevision":3,"plans":[{"projectId":"peer","recordId":"` + httpTestPeerRecordID + `","recordRevision":6,"planRevision":2,"activityCount":4},{"projectId":"project","recordId":"` + httpTestRecordID + `","recordRevision":5,"planRevision":0,"activityCount":1}]}`
	var received, want any
	if err := json.Unmarshal(response.Body.Bytes(), &received); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(received, want) {
		t.Fatalf("unexpected scope response: %s", response.Body)
	}

	data.scope.Mode = "local"
	data.scope.Plans = data.scope.Plans[1:]
	response = request(path, oauthTestAccessToken)
	if response.Code != http.StatusOK || data.calls != 2 || data.actor.InstallationID != "installation" ||
		data.actor.TenantID != "installed-tenant" || !strings.Contains(response.Body.String(), `"mode":"local"`) {
		t.Fatalf("unexpected application scope response %d: %s", response.Code, response.Body)
	}

	data.err = &store.Error{Status: http.StatusConflict, Code: "record_plan_schedule_incomplete_scope", Message: "The schedule scope is incomplete"}
	response = request(path, testToken)
	if response.Code != http.StatusConflict || data.calls != 3 ||
		!strings.Contains(response.Body.String(), `"code":"record_plan_schedule_incomplete_scope"`) || strings.Contains(response.Body.String(), `"plans"`) {
		t.Fatalf("unexpected incomplete scope response %d: %s", response.Code, response.Body)
	}
}
