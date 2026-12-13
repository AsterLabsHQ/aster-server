package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type recordPlanScheduleScopeTestStore struct {
	testStore
	planningbiz.RecordPlanScheduleOperations
	actor         testworld.Actor
	project, root string
	scope         planningbiz.RecordPlanScheduleScope
	err           error
	calls         int
}

func (s *recordPlanScheduleScopeTestStore) DiscoverRecordPlanScheduleScope(_ context.Context, actor planningmodel.Actor, projectID, rootID string) (planningbiz.RecordPlanScheduleScope, error) {
	s.actor, s.project, s.root = planningActorPrincipal(actor), projectID, rootID
	s.calls++
	return s.scope, s.err
}

func (s *recordPlanScheduleScopeTestStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func TestRecordPlanScheduleStorageCountersStayInternalHTTP(t *testing.T) {
	for _, result := range []any{
		planningmodel.RecordPlanSchedulePreview{RecordRevision: 8},
		planningmodel.RecordPlanScheduleApplyResult{RecordRevision: 8},
		planningmodel.CrossProjectPlanSchedulePlanPreview{RecordRevision: 8},
		planningmodel.CrossProjectPlanSchedulePlanResult{RecordRevision: 8},
	} {
		raw, err := json.Marshal(result)
		if err != nil || strings.Contains(string(raw), "recordRevision") {
			t.Fatalf("unexpected storage counters in %T: %s, %v", result, raw, err)
		}
	}
}

func TestRecordPlanScheduleScopeHTTP(t *testing.T) {
	data := &recordPlanScheduleScopeTestStore{scope: planningbiz.RecordPlanScheduleScope{
		Mode:             "joint",
		ScopeRevision:    "7777777777777777777777777777777777777777777777777777777777777777",
		CalendarRevision: 3,
		Plans: []planningdata.RecordPlanScheduleScopePlan{
			{CrossProjectPlanReference: planningdata.CrossProjectPlanReference{ProjectID: "peer", RecordID: httpTestPeerRecordID}, RecordRevision: 6, PlanRevision: 2, ActivityCount: 1,
				Activities: []planningdata.RecordPlanScheduleScopeActivity{{RowID: "node:" + httpTestPeerRecordID + ":intake", ScheduleRevision: "1111111111111111111111111111111111111111111111111111111111111111"}}},
			{CrossProjectPlanReference: planningdata.CrossProjectPlanReference{ProjectID: "project", RecordID: httpTestRecordID}, RecordRevision: 5, PlanRevision: 0, ActivityCount: 1,
				Activities: []planningdata.RecordPlanScheduleScopeActivity{{RowID: "record:" + httpTestRecordID, ScheduleRevision: "2222222222222222222222222222222222222222222222222222222222222222"}}},
		},
	}}
	server := testServer(t, data)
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
	const expected = `{"mode":"joint","scopeRevision":"7777777777777777777777777777777777777777777777777777777777777777","calendarRevision":3,"plans":[{"projectId":"peer","recordId":"` + httpTestPeerRecordID + `","planRevision":2,"activityCount":1,"activities":[{"rowId":"node:` + httpTestPeerRecordID + `:intake","scheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"}]},{"projectId":"project","recordId":"` + httpTestRecordID + `","planRevision":0,"activityCount":1,"activities":[{"rowId":"record:` + httpTestRecordID + `","scheduleRevision":"2222222222222222222222222222222222222222222222222222222222222222"}]}]}`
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
	data.scope.ScopeRevision = ""
	data.scope.Plans = data.scope.Plans[1:]
	response = request(path, oauthTestAccessToken)
	if response.Code != http.StatusForbidden || data.calls != 1 ||
		!strings.Contains(response.Body.String(), `"code":"application_operation_forbidden"`) {
		t.Fatalf("application reached schedule discovery %d: %s", response.Code, response.Body)
	}

	data.err = &errs.Error{Status: http.StatusConflict, Code: "record_plan_schedule_incomplete_scope", Message: "The schedule scope is incomplete"}
	response = request(path, testToken)
	if response.Code != http.StatusConflict || data.calls != 2 ||
		!strings.Contains(response.Body.String(), `"code":"record_plan_schedule_incomplete_scope"`) || strings.Contains(response.Body.String(), `"plans"`) {
		t.Fatalf("unexpected incomplete scope response %d: %s", response.Code, response.Body)
	}
}
