package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
)

const updatedPlanActivityRevision = "6666666666666666666666666666666666666666666666666666666666666666"

type crossProjectPlanDependencyTestStore struct {
	testStore
	planningapi.CrossProjectPlanStore
	project, root string
	query         domainplanning.CrossProjectPlanDependencyQuery
	update        domainplanning.UpdateCrossProjectPlanDependencyInput
	writeCalls    int
	readCalls     int
}

func (s *crossProjectPlanDependencyTestStore) ListCrossProjectPlanDependencies(_ context.Context, _ planningcontract.Actor, projectID, rootID string, query domainplanning.CrossProjectPlanDependencyQuery) (domainplanning.CrossProjectPlanDependencyPage, error) {
	s.project, s.root, s.query = projectID, rootID, query
	s.readCalls++
	return domainplanning.CrossProjectPlanDependencyPage{Items: []domainplanning.CrossProjectPlanDependency{}}, nil
}

func (s *crossProjectPlanDependencyTestStore) UpdateCrossProjectPlanDependency(_ context.Context, _ planningcontract.Actor, projectID, rootID string, input domainplanning.UpdateCrossProjectPlanDependencyInput) (domainplanning.RecordPlanActivityDependencyResult, error) {
	s.project, s.root, s.update = projectID, rootID, input
	s.writeCalls++
	return domainplanning.RecordPlanActivityDependencyResult{RecordID: httpTestTaskRecordID, ActivityRevision: updatedPlanActivityRevision}, nil
}

const crossProjectPlanDependencyTestPath = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/cross-project-dependencies"

func TestCrossProjectPlanDependencyReadHTTP(t *testing.T) {
	data := &crossProjectPlanDependencyTestStore{}
	server := signedInTestServer(t, data)
	for _, query := range []string{"?limit=0", "?limit=101", "?cursor=one&cursor=two", "?projectId=peer", "?cursor=%ZZ"} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, crossProjectPlanDependencyTestPath+query, nil))
		if response.Code != http.StatusBadRequest {
			t.Errorf("query %q returned %d: %s", query, response.Code, response.Body)
		}
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, crossProjectPlanDependencyTestPath+"?limit=3&cursor=next", nil))
	if response.Code != http.StatusOK || data.readCalls != 1 || data.project != "project" || data.root != httpTestRecordID ||
		data.query.Limit != 3 || data.query.Cursor != "next" || !strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("unexpected list response %d: %s, captured %+v", response.Code, response.Body, data)
	}
}

func TestCrossProjectPlanDependencyPatchHTTP(t *testing.T) {
	data := &crossProjectPlanDependencyTestStore{}
	server := signedInTestServer(t, data)
	patch := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPatch, crossProjectPlanDependencyTestPath, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	const predecessor = `"predecessor":{"projectId":"peer","rootRecordId":"` + httpTestPeerRecordID + `","activityId":"node:` + httpTestPeerRecordID + `:review"}`
	for _, body := range []string{
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","kind":"finish_to_start"}`,
		`{"revision":0,"targetId":"record:` + httpTestTaskRecordID + `","kind":"finish_to_start",` + predecessor + `}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","remove":null,` + predecessor + `}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","remove":true,"kind":"finish_to_finish",` + predecessor + `}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"node:` + httpTestRecordID + `:ship","kind":"start_to_start",` + predecessor + `}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","kind":"finish_to_start","scheduleLinked":null,` + predecessor + `}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","remove":true,"scheduleLinked":false,` + predecessor + `}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","kind":"finish_to_start","predecessor":{"projectId":"peer","projectId":"other","rootRecordId":"` + httpTestRecordID + `","activityId":"record:` + httpTestTaskRecordID + `"}}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","kind":"finish_to_start","predecessor":{"projectId":"peer","rootRecordId":"` + httpTestRecordID + `","activityId":"node:<invalid>:review"}}`,
	} {
		response := patch(body)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("request %s returned %d: %s", body, response.Code, response.Body)
		}
	}
	response := patch(`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","kind":"finish_to_start",` + predecessor + `}`)
	expected := domainplanning.UpdateCrossProjectPlanDependencyInput{
		Revision: "5555555555555555555555555555555555555555555555555555555555555555", TargetID: "record:" + httpTestTaskRecordID, Kind: "finish_to_start",
		Predecessor: domainplanning.CrossProjectPlanEndpoint{ProjectID: "peer", RootRecordID: httpTestPeerRecordID, ActivityID: "node:" + httpTestPeerRecordID + ":review"},
	}
	if response.Code != http.StatusOK || data.writeCalls != 1 || data.project != "project" || data.root != httpTestRecordID ||
		data.update != expected || !strings.Contains(response.Body.String(), `"revision":"`+updatedPlanActivityRevision+`"`) {
		t.Fatalf("unexpected update response %d: %s, captured %+v", response.Code, response.Body, data)
	}
	response = patch(`{"revision":"6666666666666666666666666666666666666666666666666666666666666666","targetId":"record:` + httpTestTaskRecordID + `","remove":true,` + predecessor + `}`)
	expected.Revision, expected.Remove, expected.Kind = "6666666666666666666666666666666666666666666666666666666666666666", true, ""
	if response.Code != http.StatusOK || data.writeCalls != 2 || data.update != expected {
		t.Fatalf("unexpected removal response %d: %s, captured %+v", response.Code, response.Body, data)
	}
	response = patch(`{"revision":"7777777777777777777777777777777777777777777777777777777777777777","targetId":"node:` + httpTestRecordID + `:ship","kind":"finish_to_start",` + predecessor + `}`)
	expected.TargetID, expected.Revision, expected.Remove, expected.Kind = "node:"+httpTestRecordID+":ship", "7777777777777777777777777777777777777777777777777777777777777777", false, "finish_to_start"
	if response.Code != http.StatusOK || data.writeCalls != 3 || data.update != expected {
		t.Fatalf("unexpected node start dependency response %d: %s, captured %+v", response.Code, response.Body, data)
	}
	response = patch(`{"revision":"8888888888888888888888888888888888888888888888888888888888888888","targetId":"node:` + httpTestRecordID + `:ship","kind":"finish_to_start","scheduleLinked":false,` + predecessor + `}`)
	if response.Code != http.StatusOK || data.writeCalls != 4 || data.update.ScheduleLinked == nil || *data.update.ScheduleLinked {
		t.Fatalf("explicit false was not passed to the store: %d %s", response.Code, response.Body)
	}
}
