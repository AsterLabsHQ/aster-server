package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const crossProjectScheduleApplicationID = "96cc5edf-efe1-44f9-b8ff-a0a8fad6c56c"

type crossProjectScheduleTestStore struct {
	testStore
	planningbiz.RecordPlanScheduleOperations
	previewCalls, applyCalls int
	input                    planningbiz.CrossProjectPlanScheduleInput
	apply                    planningbiz.ApplyCrossProjectPlanScheduleInput
	preview                  planningbiz.CrossProjectPlanSchedulePreview
	undoCalls                int
	undoApplicationID        string
	undoActor                testworld.Actor
	undoError                error
}

func (s *crossProjectScheduleTestStore) PreviewCrossProjectPlanSchedule(_ context.Context, _ planningmodel.Actor, input planningbiz.CrossProjectPlanScheduleInput) (planningbiz.CrossProjectPlanSchedulePreview, error) {
	s.previewCalls++
	s.input = input
	return s.preview, nil
}

func (s *crossProjectScheduleTestStore) ApplyCrossProjectPlanSchedule(_ context.Context, _ planningmodel.Actor, input planningbiz.ApplyCrossProjectPlanScheduleInput) (planningbiz.CrossProjectPlanScheduleApplyResult, error) {
	s.applyCalls++
	s.apply = input
	return planningbiz.CrossProjectPlanScheduleApplyResult{CalendarRevision: 2, ChangedCount: 2, ApplicationID: crossProjectScheduleApplicationID}, nil
}

func (s *crossProjectScheduleTestStore) UndoCrossProjectPlanSchedule(_ context.Context, actor planningmodel.Actor, applicationID string) (planningbiz.CrossProjectPlanScheduleApplyResult, error) {
	s.undoCalls++
	s.undoActor, s.undoApplicationID = planningActorPrincipal(actor), applicationID
	return planningbiz.CrossProjectPlanScheduleApplyResult{CalendarRevision: 2, ChangedCount: 2}, s.undoError
}

func (s *crossProjectScheduleTestStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func TestCrossProjectPlanScheduleHTTP(t *testing.T) {
	data := &crossProjectScheduleTestStore{preview: planningbiz.CrossProjectPlanSchedulePreview{CalendarRevision: 2}}
	server := signedInTestServer(t, data)
	post := func(operation, fields string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/open/v1/cross-project-plan-schedules:"+operation, strings.NewReader("{"+fields+"}"))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	const plans = `"plans":[{"projectId":"a","recordId":"` + httpTestRecordID + `"},{"projectId":"b","recordId":"` + httpTestPeerRecordID + `"}]`
	const dates = `"direction":"forward","anchorDate":"2026-12-07"`
	const duration = `"durations":[{"projectId":"a","rootRecordId":"` + httpTestRecordID + `","activityId":"record:` + httpTestTaskRecordID + `","workdays":3}]`
	hash := strings.Repeat("a", 64)
	for _, fields := range []string{
		dates,
		plans + `,"direction":"forward","anchorDate":"2026-02-29"`,
		plans + "," + dates + `,"previewHash":"` + hash + `"`,
		plans + "," + dates + `,"fixed":null`,
		plans + "," + dates + `,"fixed":[{"projectId":"a","rootRecordId":"` + httpTestRecordID + `","activityId":"node:bad:"}]`,
		plans + "," + dates + `,"durations":[{"projectId":"a","rootRecordId":"` + httpTestRecordID + `","activityId":"record:` + httpTestTaskRecordID + `","workdays":0}]`,
		`"plans":[{"projectId":"a","projectId":"b","recordId":"` + httpTestRecordID + `"},{"projectId":"b","recordId":"` + httpTestPeerRecordID + `"}],` + dates,
	} {
		response := post("preview", fields)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("invalid request %s: %d %s", fields, response.Code, response.Body)
		}
	}
	response := post("preview", plans+","+dates+","+duration)
	if response.Code != http.StatusOK || data.previewCalls != 1 || len(data.input.Plans) != 2 || data.input.Plans[1].ProjectID != "b" ||
		len(data.input.Durations) != 1 || data.input.Durations[0].ActivityID != "record:"+httpTestTaskRecordID || data.input.Durations[0].Workdays != 3 {
		t.Fatalf("unexpected preview: %d %s, captured %+v", response.Code, response.Body, data.input)
	}
	response = post("apply", plans+","+dates)
	if response.Code != http.StatusBadRequest || data.applyCalls != 0 {
		t.Fatalf("apply without hash: %d %s", response.Code, response.Body)
	}
	response = post("apply", plans+","+dates+`,"previewHash":"`+hash+`"`)
	if response.Code != http.StatusOK || data.applyCalls != 1 || data.apply.PreviewHash != hash ||
		!strings.Contains(response.Body.String(), `"changedCount":2`) ||
		!strings.Contains(response.Body.String(), `"applicationId":"`+crossProjectScheduleApplicationID+`"`) {
		t.Fatalf("unexpected apply: %d %s, captured %+v", response.Code, response.Body, data.apply)
	}
}

func TestCrossProjectPlanScheduleChangeHTTP(t *testing.T) {
	origin := planningdata.CrossProjectPlanEndpoint{ProjectID: "a", RootRecordID: httpTestRecordID, ActivityID: "record:" + httpTestTaskRecordID}
	data := &crossProjectScheduleTestStore{preview: planningbiz.CrossProjectPlanSchedulePreview{
		Plans: []planningdata.CrossProjectPlanSchedulePlanPreview{{
			ProjectID: "b", RecordID: httpTestPeerRecordID,
			Items: []planningdata.CrossProjectPlanScheduleItem{{
				RecordPlanScheduleItem: planningdata.RecordPlanScheduleItem{RowID: "node:" + httpTestPeerRecordID + ":close", Reason: "dependency"},
				RelatedActivities:      []planningdata.CrossProjectPlanEndpoint{origin},
			}},
		}},
	}}
	server := signedInTestServer(t, data)
	post := func(operation, fields string) *httptest.ResponseRecorder {
		t.Helper()
		const shared = `"plans":[{"projectId":"a","recordId":"` + httpTestRecordID + `"},{"projectId":"b","recordId":"` + httpTestPeerRecordID + `"}],"direction":"forward"`
		request := httptest.NewRequest(http.MethodPost, "/open/v1/cross-project-plan-schedules:"+operation, strings.NewReader("{"+shared+","+fields+"}"))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	const task = `"projectId":"a","rootRecordId":"` + httpTestRecordID + `","activityId":"record:` + httpTestTaskRecordID + `"`
	const node = `"projectId":"b","rootRecordId":"` + httpTestPeerRecordID + `","activityId":"node:` + httpTestPeerRecordID + `:close"`
	const originProof = `"schedule":{"startDate":"2026-12-07","dueDate":"2026-12-08","estimateMinutes":0},"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"`
	const scopeProof = `"expectedScopeRevision":"7777777777777777777777777777777777777777777777777777777777777777"`
	const exact = originProof + "," + scopeProof
	const simple = `"change":{` + task + `,"date":"2026-12-07","keep":[{` + node + `}]}`
	for _, fields := range []string{
		`"change":null`,
		`"change":{` + task + `}`,
		`"change":{` + task + `,"date":null,"workdays":3}`,
		`"change":{"projectId":"a","activityId":"record:` + httpTestTaskRecordID + `","date":"2026-12-07"}`,
		`"change":{` + task + `,"date":"2026-02-29"}`,
		`"change":{` + task + `,"workdays":367}`,
		`"change":{` + task + `,"workdays":2,"keep":null}`,
		`"change":{` + task + `,"workdays":2,"keep":[{"projectId":"b","rootRecordId":"` + httpTestPeerRecordID + `","activityId":"unknown"}]}`,
		`"change":{` + task + `,"workdays":2,"keep":[{` + node + `,"unknown":1}]}`,
		`"change":{` + task + `,"workdays":2,"workdays":3}`,
		`"change":{` + task + `,"workdays":2,"expectedRecordRevision":1}`,
		`"change":{` + node + `,` + exact + `,"expectedPlanRevision":0}`,
		`"change":{` + node + `,` + originProof + `}`,
		`"change":{` + node + `,` + originProof + `,"expectedScopeRevision":"bad"}`,
		`"change":{` + task + `,"workdays":2,` + scopeProof + `}`,
		`"change":{` + task + `,` + exact + `,"date":"2026-12-07"}`,
		simple + `,"anchorDate":""`,
		simple + `,"durations":[]`,
		simple + `,"fixed":[]`,
	} {
		if response := post("preview", fields); response.Code != http.StatusBadRequest || data.previewCalls != 0 {
			t.Errorf("invalid change %s: %d %s, calls %d", fields, response.Code, response.Body, data.previewCalls)
		}
	}
	response := post("preview", simple)
	change := data.input.Change
	if response.Code != http.StatusOK || data.previewCalls != 1 || change == nil ||
		change.CrossProjectPlanEndpoint != origin || change.Date != "2026-12-07" || len(change.Keep) != 1 || change.Keep[0].ActivityID != "node:"+httpTestPeerRecordID+":close" ||
		!strings.Contains(response.Body.String(), `"rowId":"node:`+httpTestPeerRecordID+`:close"`) ||
		!strings.Contains(response.Body.String(), `"relatedActivities":[{"projectId":"a","rootRecordId":"`+httpTestRecordID+`","activityId":"record:`+httpTestTaskRecordID+`"}]`) ||
		strings.Contains(response.Body.String(), `"relatedRowIds"`) {
		t.Fatalf("unexpected preview: %d %s, captured %+v", response.Code, response.Body, change)
	}
	hash := strings.Repeat("a", 64)
	response = post("apply", `"change":{`+node+`,`+exact+`},"previewHash":"`+hash+`"`)
	change = data.apply.Change
	if response.Code != http.StatusOK || data.applyCalls != 1 || data.apply.PreviewHash != hash || change == nil ||
		change.Schedule == nil || change.Schedule.DueDate != "2026-12-08" ||
		change.ExpectedScopeRevision != "7777777777777777777777777777777777777777777777777777777777777777" ||
		change.ExpectedScheduleRevision != "1111111111111111111111111111111111111111111111111111111111111111" {
		t.Fatalf("unexpected exact node apply: %d %s, captured %+v", response.Code, response.Body, data.apply)
	}
	response = post("preview", `"change":{`+task+`,"plannedDuration":{"workdays":2}}`)
	change = data.input.Change
	if response.Code != http.StatusOK || change == nil || change.PlannedDuration == nil || change.PlannedDuration.Workdays == nil || *change.PlannedDuration.Workdays != 2 {
		t.Fatalf("unexpected planned duration preview: %d %s, captured %+v", response.Code, response.Body, data.input)
	}
}

func TestCrossProjectPlanScheduleUndoHTTP(t *testing.T) {
	data := &crossProjectScheduleTestStore{}
	server := testServer(t, data)
	post := func(token, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/open/v1/cross-project-plan-schedules:undo", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	valid := `{"applicationId":"` + crossProjectScheduleApplicationID + `"}`
	if response := post("", valid); response.Code != http.StatusUnauthorized || data.undoCalls != 0 {
		t.Fatalf("undo without credentials: %d %s", response.Code, response.Body)
	}
	for _, body := range []string{
		`{}`,
		`null`,
		`{"applicationId":null}`,
		`{"applicationId":1}`,
		`{"applicationId":"invalid"}`,
		`{"applicationId":"` + strings.ToUpper(crossProjectScheduleApplicationID) + `"}`,
		`{"applicationId":"` + strings.ReplaceAll(crossProjectScheduleApplicationID, "-", "") + `"}`,
		`{"applicationId":"urn:uuid:` + crossProjectScheduleApplicationID + `"}`,
		`{"applicationId":"` + crossProjectScheduleApplicationID + `","applicationId":"` + crossProjectScheduleApplicationID + `"}`,
		`{"ApplicationId":"` + crossProjectScheduleApplicationID + `"}`,
		`{"applicationId":"` + crossProjectScheduleApplicationID + `","plans":[]}`,
		valid + `{}`,
	} {
		if response := post(testToken, body); response.Code != http.StatusBadRequest || data.undoCalls != 0 {
			t.Errorf("invalid undo request %s: %d %s, calls %d", body, response.Code, response.Body, data.undoCalls)
		}
	}
	response := post(testToken, valid)
	if response.Code != http.StatusOK || data.undoCalls != 1 || data.undoApplicationID != crossProjectScheduleApplicationID ||
		data.undoActor.TenantID != "tenant" || data.undoActor.MemberID != "member" ||
		!strings.Contains(response.Body.String(), `"changedCount":2`) || strings.Contains(response.Body.String(), `"applicationId"`) {
		t.Fatalf("member undo: %d %s, application %s, actor %+v", response.Code, response.Body, data.undoApplicationID, data.undoActor)
	}
	response = post(oauthTestAccessToken, valid)
	if response.Code != http.StatusForbidden || data.undoCalls != 1 ||
		!strings.Contains(response.Body.String(), `"code":"application_operation_forbidden"`) {
		t.Fatalf("application reached schedule undo: %d %s", response.Code, response.Body)
	}
	data.undoError = &errs.Error{Status: http.StatusConflict, Code: "stale_cross_project_plan_schedule_application"}
	if response := post(testToken, valid); response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), `"code":"stale_cross_project_plan_schedule_application"`) {
		t.Fatalf("stale undo: %d %s", response.Code, response.Body)
	}
}
