package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

func TestRecordPlanHTTPValidation(t *testing.T) {
	server := signedInTestServer(t, &testStore{})
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan"
	for _, body := range []string{
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","nodeSchedules":[],"milestones":[]}`,
		`{"recordRevision":0,"revision":0,"nodeSchedules":[],"milestones":[]}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"1111111111111111111111111111111111111111111111111111111111111111","nodeSchedules":null,"milestones":[]}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"1111111111111111111111111111111111111111111111111111111111111111","nodeSchedules":[{"nodeId":"a","schedule":null}],"milestones":[]}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"1111111111111111111111111111111111111111111111111111111111111111","nodeSchedules":[{"nodeId":"a","schedule":{"dueDate":"2026-12-08","dueDate":"2026-12-09"}}],"milestones":[]}`,
		`{"recordRevision":"1111111111111111111111111111111111111111111111111111111111111111","revision":"1111111111111111111111111111111111111111111111111111111111111111","nodeSchedules":[],"milestones":[{"id":"a","title":"Delivery","date":"2026-12-08","recordId":"other"}]}`,
	} {
		request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("request %s returned %d: %s", body, response.Code, response.Body)
		}
	}
}

type recordPlanTestStore struct {
	testStore
	recordPlanTestStoreInterface
	project, record, task string
	input                 planningbiz.UpdateRecordPlanInput
	dependencyInput       planningbiz.UpdateRecordPlanTaskDependenciesInput
	activityInput         planningbiz.UpdateRecordPlanActivityDependenciesInput
}

func (s *recordPlanTestStore) UpdateRecordPlan(_ context.Context, _ planningmodel.Actor, projectID, recordID string, input planningbiz.UpdateRecordPlanInput) (planningbiz.RecordPlanSettings, error) {
	s.project, s.record, s.input = projectID, recordID, input
	settings := input.RecordPlanSettings
	settings.RevisionToken = input.SettingsRevision
	return settings, nil
}

func (s *recordPlanTestStore) UpdateRecordPlanTaskDependencies(_ context.Context, _ planningmodel.Actor, projectID, recordID, taskID string, input planningbiz.UpdateRecordPlanTaskDependenciesInput) (planningbiz.RecordPlanTaskDependencyResult, error) {
	s.project, s.record, s.task, s.dependencyInput = projectID, recordID, taskID, input
	return planningbiz.RecordPlanTaskDependencyResult{TaskID: taskID, ActivityRevision: input.Revision}, nil
}

func (s *recordPlanTestStore) UpdateRecordPlanActivityDependencies(_ context.Context, _ planningmodel.Actor, projectID, recordID string, input planningbiz.UpdateRecordPlanActivityDependenciesInput) (planningbiz.RecordPlanActivityDependencyResult, error) {
	s.project, s.record, s.activityInput = projectID, recordID, input
	return planningbiz.RecordPlanActivityDependencyResult{RecordID: recordID, ActivityRevision: input.Revision}, nil
}

func TestActivityDependencyPatchHTTP(t *testing.T) {
	data := &recordPlanTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/activity-dependencies"
	for _, body := range []string{
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","set":[]}`,
		`{"targetId":"node:` + httpTestRecordID + `:review"}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"milestone:root:delivery"}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"node:` + httpTestRecordID + `:review:extra"}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"node:` + httpTestRecordID + `:review","set":null}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","remove":["node:` + httpTestRecordID + `:"]}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","set":[{"predecessorId":"node:` + httpTestRecordID + `:review","kind":"finish_to_finish","kind":"finish_to_start"}]}`,
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"record:` + httpTestTaskRecordID + `","set":[{"predecessorId":"node:` + httpTestRecordID + `:review","kind":"finish_to_finish","scheduleLinked":"false"}]}`,
	} {
		request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json"`) {
			t.Errorf("request %s returned %d: %s", body, response.Code, response.Body)
		}
	}
	request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(
		`{"revision":"5555555555555555555555555555555555555555555555555555555555555555","targetId":"node:`+httpTestRecordID+`:review","set":[{"predecessorId":"record:`+httpTestTaskRecordID+`","kind":"finish_to_finish","scheduleLinked":false}],"remove":["node:`+httpTestRecordID+`:verify"]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	input := data.activityInput
	if response.Code != http.StatusOK || data.project != "project" || data.record != httpTestRecordID || input.Revision != "5555555555555555555555555555555555555555555555555555555555555555" || input.TargetID != "node:"+httpTestRecordID+":review" ||
		len(input.Set) != 1 || input.Set[0].PredecessorID != "record:"+httpTestTaskRecordID || input.Set[0].Kind != "finish_to_finish" ||
		input.Set[0].ScheduleLinked == nil || *input.Set[0].ScheduleLinked || len(input.Remove) != 1 || input.Remove[0] != "node:"+httpTestRecordID+":verify" {
		t.Fatalf("activity dependency response %d: %s, captured %q %q %+v", response.Code, response.Body, data.project, data.record, input)
	}
}

func TestTaskDependencyPatchHTTP(t *testing.T) {
	data := &recordPlanTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/task-dependencies/" + httpTestPeerRecordID
	cases := []struct {
		body   string
		status int
	}{
		{`{"set":[]}`, http.StatusBadRequest},
		{`{"revision":0,"remove":[]}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","set":null}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","remove":[null]}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","set":[{"predecessorId":"previous","kind":"unknown"}]}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","set":[{"predecessorId":"previous","kind":"finish_to_start","extra":true}]}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","set":[{"predecessorId":"previous","kind":"finish_to_start","kind":"finish_to_finish"}]}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","set":[{"predecessorId":"previous","kind":"finish_to_start","scheduleLinked":null}]}`, http.StatusBadRequest},
		{`{"revision":"1111111111111111111111111111111111111111111111111111111111111111","set":[{"predecessorId":"previous","kind":"finish_to_start","scheduleLinked":true,"scheduleLinked":false}]}`, http.StatusBadRequest},
		{`{"revision":"8888888888888888888888888888888888888888888888888888888888888888","set":[{"predecessorId":"previous","kind":"finish_to_finish","scheduleLinked":true}],"remove":["another"]}`, http.StatusOK},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("%s returned %d: %s", tc.body, response.Code, response.Body)
		}
	}
	input := data.dependencyInput
	if data.project != "project" || data.record != httpTestRecordID || data.task != httpTestPeerRecordID || input.Revision != "8888888888888888888888888888888888888888888888888888888888888888" ||
		len(input.Set) != 1 || input.Set[0].PredecessorID != "previous" || input.Set[0].Kind != "finish_to_finish" ||
		input.Set[0].ScheduleLinked == nil || !*input.Set[0].ScheduleLinked ||
		len(input.Remove) != 1 || input.Remove[0] != "another" {
		t.Fatalf("task dependency delta was not passed through: %+v", input)
	}
}

func TestRecordPlanHTTPPassesIndependentRevisions(t *testing.T) {
	data := &recordPlanTestStore{}
	server := signedInTestServer(t, data)
	request := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/records/"+httpTestRecordID+"/plan", strings.NewReader(
		`{"recordRevision":"7777777777777777777777777777777777777777777777777777777777777777","revision":"1111111111111111111111111111111111111111111111111111111111111111","nodeSchedules":[{"nodeId":"a","schedule":{"dueDate":"2026-12-08"}}],"milestones":[]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	input := data.input
	if response.Code != http.StatusOK || data.project != "project" || data.record != httpTestRecordID || input.RecordRevision != "7777777777777777777777777777777777777777777777777777777777777777" ||
		input.SettingsRevision != "1111111111111111111111111111111111111111111111111111111111111111" || len(input.NodeSchedules) != 1 || input.NodeSchedules[0].Schedule.DueDate != "2026-12-08" {
		t.Fatalf("response %d: %s, captured %q %q %+v", response.Code, response.Body, data.project, data.record, input)
	}
}

func TestRecordPlanHTTPAllowsMaximumUnicodeMilestoneTitles(t *testing.T) {
	data := &recordPlanTestStore{}
	server := signedInTestServer(t, data)
	input := planningbiz.UpdateRecordPlanInput{
		RecordRevision: "1111111111111111111111111111111111111111111111111111111111111111", SettingsRevision: "1111111111111111111111111111111111111111111111111111111111111111",
		RecordPlanSettings: planningbiz.RecordPlanSettings{
			NodeSchedules: []planningdata.RecordPlanNodeSchedule{},
			Milestones:    make([]planningdata.RecordPlanMilestone, 100),
		},
	}
	for i := range input.Milestones {
		input.Milestones[i] = planningdata.RecordPlanMilestone{
			ID: fmt.Sprintf("milestone-%d", i), Title: strings.Repeat("界🌐", 100), Date: "2026-12-08",
		}
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= maxJSONBody {
		t.Fatalf("test body must exceed the ordinary limit: %d bytes", len(body))
	}
	request := httptest.NewRequest(http.MethodPut, "/open/v1/projects/project/records/"+httpTestRecordID+"/plan", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || len(data.input.Milestones) != len(input.Milestones) {
		t.Fatalf("valid large plan returned HTTP %d or was truncated", response.Code)
	}
}
