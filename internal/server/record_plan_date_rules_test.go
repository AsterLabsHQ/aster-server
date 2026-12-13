package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

type recordPlanDateRuleTestStore struct {
	testStore
	recordPlanTestStoreInterface
	input planningbiz.UpdateRecordPlanDateRulesInput
}

func (s *recordPlanDateRuleTestStore) UpdateRecordPlanDateRules(_ context.Context, _ planningmodel.Actor, projectID, recordID string, input planningbiz.UpdateRecordPlanDateRulesInput) (planningbiz.UpdateRecordPlanDateRulesResult, error) {
	s.input = input
	return planningbiz.UpdateRecordPlanDateRulesResult{SettingsRevision: input.Revision}, nil
}

func TestRecordPlanDateRulesHTTP(t *testing.T) {
	data := &recordPlanDateRuleTestStore{}
	server := signedInTestServer(t, data)
	request := func(body string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/records/"+httpTestRecordID+"/plan/date-rules", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s returned %d: %s", body, response.Code, response.Body)
		}
	}
	request(`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"2222222222222222222222222222222222222222222222222222222222222222","rules":null}`, http.StatusOK)
	if data.input.Rules != nil || data.input.Revision != planningmodel.PlanSettingsRevision(strings.Repeat("2", 64)) {
		t.Fatalf("inheritance must preserve a null rule pointer: %+v", data.input)
	}
	request(`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"3333333333333333333333333333333333333333333333333333333333333333","rules":[]}`, http.StatusOK)
	if data.input.Rules == nil || len(*data.input.Rules) != 0 {
		t.Fatalf("an empty override must keep a rule pointer: %+v", data.input)
	}
	const override = `{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"4444444444444444444444444444444444444444444444444444444444444444","rules":[{"sourceRowId":"node:` + httpTestRecordID + `:prepare","sourceDate":"finish","targetRowId":"record:` + httpTestTaskRecordID + `","targetDate":"start","offsetWorkdays":-2}]}`
	request(override, http.StatusOK)
	if data.input.Rules == nil || len(*data.input.Rules) != 1 || (*data.input.Rules)[0].OffsetWorkdays != -2 {
		t.Fatalf("signed date rule did not reach the store: %+v", data.input)
	}
	for _, invalid := range []string{
		`{"recordRevision":1,"revision":0,"rules":null}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"2222222222222222222222222222222222222222222222222222222222222222"}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":null,"rules":[]}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","rules":[]}`,
		strings.Replace(override, `"offsetWorkdays":-2`, `"offsetWorkdays":-367`, 1),
		strings.Replace(override, `"targetDate":"start"`, `"targetDate":"active"`, 1),
		strings.Replace(override, `"offsetWorkdays":-2`, `"offsetWorkdays":-2,"offsetWorkdays":0`, 1),
	} {
		request(invalid, http.StatusBadRequest)
	}
}
