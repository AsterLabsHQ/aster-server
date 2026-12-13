package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

type crossProjectPlanDateRuleTestStore struct {
	testStore
	planningbiz.CrossProjectPlanRepo
	actor         planningmodel.Actor
	project, root string
	query         planningbiz.CrossProjectPlanDateRuleQuery
	update        planningbiz.UpdateCrossProjectPlanDateRuleInput
	presets       planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput
	page          planningbiz.CrossProjectPlanDateRulePage
	writeError    error
	readCalls     int
	writeCalls    int
	presetCalls   int
	pendingCalls  int
	pending       planningbiz.PendingDateRuleRevision
}

func (s *crossProjectPlanDateRuleTestStore) ListCrossProjectPlanDateRules(_ context.Context, actor planningmodel.Actor, projectID, rootID string, query planningbiz.CrossProjectPlanDateRuleQuery) (planningbiz.CrossProjectPlanDateRulePage, error) {
	s.actor, s.project, s.root, s.query = actor, projectID, rootID, query
	s.readCalls++
	return s.page, nil
}

func (s *crossProjectPlanDateRuleTestStore) UpdateCrossProjectPlanDateRule(_ context.Context, actor planningmodel.Actor, projectID, rootID string, input planningbiz.UpdateCrossProjectPlanDateRuleInput) (planningbiz.RecordPlanActivityDependencyResult, error) {
	s.actor, s.project, s.root, s.update = actor, projectID, rootID, input
	s.writeCalls++
	return planningbiz.RecordPlanActivityDependencyResult{RecordID: httpTestTaskRecordID, ActivityRevision: updatedPlanActivityRevision}, s.writeError
}

func (s *crossProjectPlanDateRuleTestStore) ApplyRecordPlanCrossProjectDateRulePresets(_ context.Context, actor planningmodel.Actor, projectID, rootID string, input planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput) (planningbiz.RecordPlanCrossProjectDateRulePresetsResult, error) {
	s.actor, s.project, s.root, s.presets = actor, projectID, rootID, input
	s.presetCalls++
	return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{RecordID: rootID, WorkItemRevision: updatedPlanActivityRevision, ChangedCount: 2}, s.writeError
}

func (s *crossProjectPlanDateRuleTestStore) ApplyRecordPlanPendingDateRules(_ context.Context, actor planningmodel.Actor, projectID, rootID string, revision planningbiz.PendingDateRuleRevision) error {
	s.actor, s.project, s.root, s.pending = actor, projectID, rootID, revision
	s.pendingCalls++
	return s.writeError
}

func (s *crossProjectPlanDateRuleTestStore) ResolveApplicationToken(ctx context.Context, token string) (authz.InstallationBearer, error) {
	return (&applicationHTTPTestStore{}).ResolveApplicationToken(ctx, token)
}

func TestApplyRecordPlanPendingDateRulesHTTP(t *testing.T) {
	t.Parallel()
	data := &crossProjectPlanDateRuleTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/cross-project-date-rules/pending:apply"
	revision := strings.Repeat("A", 43)
	valid := `{"revision":"` + revision + `"}`
	request := func(token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	for _, token := range []string{"", oauthTestAccessToken} {
		response := request(token, valid)
		if (response.Code != http.StatusUnauthorized && response.Code != http.StatusForbidden) || data.pendingCalls != 0 {
			t.Fatalf("non-member apply reached the store: %d %s", response.Code, response.Body)
		}
	}
	for _, body := range []string{`{}`, `{"revision":"short"}`, `{"revision":null}`, strings.TrimSuffix(valid, "}") + `,"unexpected":true}`} {
		response := request(testToken, body)
		if response.Code != http.StatusBadRequest || data.pendingCalls != 0 {
			t.Errorf("malformed apply reached the store: %d %s", response.Code, response.Body)
		}
	}
	response := request(testToken, valid)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 || data.pendingCalls != 1 ||
		data.actor.MemberID() != "member" || data.project != "project" || data.root != httpTestRecordID || string(data.pending) != revision {
		t.Fatalf("unexpected pending rule apply result: %d %s", response.Code, response.Body)
	}
}

func TestApplyRecordPlanCrossProjectDateRulePresetsHTTP(t *testing.T) {
	t.Parallel()
	data := &crossProjectPlanDateRuleTestStore{}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/cross-project-date-rules:apply-presets"
	const binding = `{"key":"upstream","revision":"7777777777777777777777777777777777777777777777777777777777777777","projectId":"peer","rootRecordId":"` + httpTestPeerRecordID + `","activityId":"node:` + httpTestPeerRecordID + `:review"}`
	const plans = `[ {"projectId":"project","recordId":"` + httpTestRecordID + `"}, {"projectId":"peer","recordId":"` + httpTestPeerRecordID + `"} ]`
	body := func(bindings, plans string) string {
		return `{"revision":"5555555555555555555555555555555555555555555555555555555555555555","bindings":` + bindings + `,"plans":` + plans + `}`
	}
	valid := body("["+binding+"]", plans)
	request := func(token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	if response := request("", valid); response.Code != http.StatusUnauthorized || data.presetCalls != 0 {
		t.Fatalf("unauthenticated preset apply: %d %s", response.Code, response.Body)
	}
	for _, invalid := range []string{
		`{}`,
		body(`[]`, plans),
		body(`null`, plans),
		body(`[null]`, plans),
		body(`[`+strings.Repeat(binding+`,`, 16)+binding+`]`, plans),
		body(`[`+binding+`]`, `[{"projectId":"project","recordId":"`+httpTestRecordID+`"}]`),
		body(`[`+binding+`]`, `[`+strings.Repeat(`{"projectId":"project","recordId":"`+httpTestRecordID+`"},`, 8)+`{"projectId":"peer","recordId":"`+httpTestPeerRecordID+`"}]`),
		strings.Replace(valid, `"revision":"5555555555555555555555555555555555555555555555555555555555555555"`, `"revision":0`, 1),
		strings.Replace(valid, `"revision":"7777777777777777777777777777777777777777777777777777777777777777"`, `"revision":0`, 1),
		strings.Replace(valid, `"key":"upstream"`, `"key":"upstream","Key":"duplicate"`, 1),
		strings.Replace(valid, `"key":"upstream"`, `"unknown":"upstream"`, 1),
		strings.Replace(valid, `"recordId":"`+httpTestPeerRecordID+`"`, `"recordId":"`+httpTestPeerRecordID+`","unexpected":true`, 1),
		strings.Replace(valid, `"activityId":"node:`+httpTestPeerRecordID+`:review"`, `"activityId":null`, 1),
		strings.Replace(valid, `"activityId":"node:`+httpTestPeerRecordID+`:review"`, `"activityId":"other"`, 1),
		valid + `{}`,
	} {
		response := request(testToken, invalid)
		if response.Code != http.StatusBadRequest || data.presetCalls != 0 || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("invalid preset apply %s: %d %s", invalid, response.Code, response.Body)
		}
	}
	response := request(testToken, valid)
	if response.Code != http.StatusOK || data.presetCalls != 1 || data.actor.MemberID() != "member" || data.project != "project" || data.root != httpTestRecordID ||
		!strings.Contains(response.Body.String(), `"recordId":"`+httpTestRecordID+`"`) || !strings.Contains(response.Body.String(), `"revision":"`+updatedPlanActivityRevision+`"`) ||
		!strings.Contains(response.Body.String(), `"changedCount":2`) || data.presets.Revision != "5555555555555555555555555555555555555555555555555555555555555555" || len(data.presets.Bindings) != 1 ||
		!slices.Equal(data.presets.Plans, []planningdata.CrossProjectPlanReference{{ProjectID: "project", RecordID: httpTestRecordID}, {ProjectID: "peer", RecordID: httpTestPeerRecordID}}) {
		t.Fatalf("unexpected preset response %d: %s, captured %+v", response.Code, response.Body, data.presets)
	}
	got := data.presets.Bindings[0]
	if got.Key != "upstream" || got.Revision != "7777777777777777777777777777777777777777777777777777777777777777" || got.CrossProjectPlanEndpoint != (planningdata.CrossProjectPlanEndpoint{ProjectID: "peer", RootRecordID: httpTestPeerRecordID, ActivityID: "node:" + httpTestPeerRecordID + ":review"}) {
		t.Fatalf("unexpected peer binding: %+v", got)
	}
	data.writeError = &errs.Error{Status: http.StatusConflict, Code: "cross_project_date_rule_preset_conflict"}
	response = request(oauthTestAccessToken, valid)
	if response.Code != http.StatusConflict || data.presetCalls != 2 || data.actor.InstallationID() != "installation" ||
		!strings.Contains(response.Body.String(), `"code":"cross_project_date_rule_preset_conflict"`) {
		t.Fatalf("unexpected app conflict %d: %s, actor %+v", response.Code, response.Body, data.actor)
	}
}

func TestCrossProjectPlanDateRulesHTTP(t *testing.T) {
	endpoint := planningdata.CrossProjectPlanEndpoint{ProjectID: "peer", RootRecordID: httpTestPeerRecordID, ActivityID: "node:" + httpTestPeerRecordID + ":review"}
	data := &crossProjectPlanDateRuleTestStore{page: planningbiz.CrossProjectPlanDateRulePage{
		Items: []planningdata.CrossProjectPlanDateRule{{
			ID: "039fb297-f23e-47f4-9075-10f654ef2367", Source: endpoint, SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 0,
			Target: planningdata.CrossProjectPlanEndpoint{ProjectID: "project", RootRecordID: httpTestRecordID, ActivityID: "record:" + httpTestTaskRecordID},
		}},
		NextCursor: "later",
	}}
	server := testServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/cross-project-date-rules"
	request := func(method, query, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path+query, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	if response := request(http.MethodGet, "", "", ""); response.Code != http.StatusUnauthorized || data.readCalls != 0 {
		t.Fatalf("unauthenticated list: %d %s", response.Code, response.Body)
	}
	for _, query := range []string{"?limit=101", "?limit=1&limit=2", "?cursor=one&cursor=two", "?projectId=peer", "?cursor=%ZZ"} {
		if response := request(http.MethodGet, query, testToken, ""); response.Code != http.StatusBadRequest || data.readCalls != 0 {
			t.Errorf("invalid list query %q: %d %s", query, response.Code, response.Body)
		}
	}
	response := request(http.MethodGet, "?limit=3&cursor=next", oauthTestAccessToken, "")
	if response.Code != http.StatusOK || data.readCalls != 1 || data.project != "project" || data.root != httpTestRecordID ||
		data.actor.InstallationID() != "installation" || data.query.Limit != 3 || data.query.Cursor != "next" ||
		!strings.Contains(response.Body.String(), `"offsetWorkdays":0`) || !strings.Contains(response.Body.String(), `"nextCursor":"later"`) {
		t.Fatalf("unexpected list response %d: %s, captured %+v", response.Code, response.Body, data)
	}

	const source = `"source":{"projectId":"peer","rootRecordId":"` + httpTestPeerRecordID + `","activityId":"node:` + httpTestPeerRecordID + `:review"}`
	const scope = `"plans":[{"projectId":"project","recordId":"` + httpTestRecordID + `"},{"projectId":"peer","recordId":"` + httpTestPeerRecordID + `"}]`
	const fields = `"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","sourceDate":"finish","targetDate":"start",` + source
	const set = "{" + fields + `,"offsetWorkdays":0,` + scope + "}"
	const remove = "{" + fields + `,"remove":true}`
	if response := request(http.MethodPatch, "", "", set); response.Code != http.StatusUnauthorized || data.writeCalls != 0 {
		t.Fatalf("unauthenticated patch: %d %s", response.Code, response.Body)
	}
	for _, body := range []string{
		`{}`,
		"{" + fields + "}",
		"{" + fields + "," + scope + "}",
		"{" + fields + `,"offsetWorkdays":null,` + scope + "}",
		"{" + fields + `,"offsetWorkdays":367,` + scope + "}",
		"{" + fields + `,"offsetWorkdays":-367,` + scope + "}",
		"{" + fields + `,"offsetWorkdays":0,"plans":[]}`,
		"{" + fields + `,"offsetWorkdays":0,"plans":[{"projectId":"project","recordId":"` + httpTestRecordID + `"},{"projectId":"peer","recordId":"` + httpTestPeerRecordID + `","unknown":true}]}`,
		"{" + fields + `,"remove":true,"offsetWorkdays":0}`,
		"{" + fields + `,"remove":true,"plans":[]}`,
		strings.Replace(set, `"targetDate":"start"`, `"targetDate":"created"`, 1),
		strings.Replace(set, `"rootRecordId":"`+httpTestPeerRecordID+`"`, `"rootRecordId":"`+httpTestPeerRecordID+`","rootRecordId":"duplicate"`, 1),
		set + `{}`,
	} {
		response := request(http.MethodPatch, "", testToken, body)
		if response.Code != http.StatusBadRequest || data.writeCalls != 0 || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("invalid patch %s: %d %s", body, response.Code, response.Body)
		}
	}
	response = request(http.MethodPatch, "", testToken, set)
	if response.Code != http.StatusOK || data.writeCalls != 1 || data.actor.MemberID() != "member" || data.project != "project" || data.root != httpTestRecordID ||
		data.update.Revision != "5555555555555555555555555555555555555555555555555555555555555555" || data.update.TargetID != "record:"+httpTestTaskRecordID || data.update.Source != endpoint ||
		data.update.SourceDate != "finish" || data.update.TargetDate != "start" || data.update.OffsetWorkdays == nil || *data.update.OffsetWorkdays != 0 ||
		!slices.Equal(data.update.Plans, []planningdata.CrossProjectPlanReference{{ProjectID: "project", RecordID: httpTestRecordID}, {ProjectID: "peer", RecordID: httpTestPeerRecordID}}) ||
		!strings.Contains(response.Body.String(), `"revision":"`+updatedPlanActivityRevision+`"`) {
		t.Fatalf("unexpected patch response %d: %s, captured %+v", response.Code, response.Body, data.update)
	}
	response = request(http.MethodPatch, "", oauthTestAccessToken, remove)
	if response.Code != http.StatusOK || data.writeCalls != 2 || data.actor.InstallationID() != "installation" ||
		!data.update.Remove || data.update.OffsetWorkdays != nil || data.update.Plans != nil {
		t.Fatalf("unexpected remove response %d: %s, captured %+v", response.Code, response.Body, data.update)
	}
	data.writeError = &errs.Error{Status: http.StatusConflict, Code: "record_plan_schedule_cycle"}
	response = request(http.MethodPatch, "", testToken, set)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"record_plan_schedule_cycle"`) {
		t.Fatalf("unexpected cycle response %d: %s", response.Code, response.Body)
	}
}
