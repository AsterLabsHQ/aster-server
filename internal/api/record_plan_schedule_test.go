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

type recordPlanScheduleTestStore struct {
	testStore
	planningapi.RecordPlanScheduleStore
	projectID string
	recordID  string
	preview   domainplanning.RecordPlanScheduleInput
	apply     domainplanning.ApplyRecordPlanScheduleInput
	undoID    string
}

func (s *recordPlanScheduleTestStore) PreviewRecordPlanSchedule(_ context.Context, _ planningcontract.Actor, projectID, recordID string, input domainplanning.RecordPlanScheduleInput) (domainplanning.RecordPlanSchedulePreview, error) {
	s.projectID, s.recordID, s.preview = projectID, recordID, input
	return domainplanning.RecordPlanSchedulePreview{}, nil
}

func (s *recordPlanScheduleTestStore) ApplyRecordPlanSchedule(_ context.Context, _ planningcontract.Actor, projectID, recordID string, input domainplanning.ApplyRecordPlanScheduleInput) (domainplanning.RecordPlanScheduleApplyResult, error) {
	s.projectID, s.recordID, s.apply = projectID, recordID, input
	return domainplanning.RecordPlanScheduleApplyResult{}, nil
}

func (s *recordPlanScheduleTestStore) UndoRecordPlanSchedule(_ context.Context, _ planningcontract.Actor, projectID, recordID, applicationID string) (domainplanning.RecordPlanScheduleApplyResult, error) {
	s.projectID, s.recordID, s.undoID = projectID, recordID, applicationID
	return domainplanning.RecordPlanScheduleApplyResult{ChangedCount: 2}, nil
}

func TestRecordPlanScheduleHTTP(t *testing.T) {
	data := &recordPlanScheduleTestStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/records/" + httpTestRecordID + "/plan/schedule:"
	request := func(operation, body string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path+operation, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s %s returned %d: %s", operation, body, response.Code, response.Body)
		}
	}
	const options = `{"anchorDate":"2026-12-04","direction":"forward","durations":[{"rowId":"record:` + httpTestTaskRecordID + `","workdays":2}],"fixedRowIds":["node:` + httpTestRecordID + `:approve"]`
	hash := strings.Repeat("ab", 32)
	request("preview", options+`}`, http.StatusOK)
	if data.projectID != "project" || data.recordID != httpTestRecordID || data.preview.AnchorDate != "2026-12-04" || data.preview.Direction != "forward" ||
		len(data.preview.Durations) != 1 || data.preview.Durations[0].RowID != "record:"+httpTestTaskRecordID || data.preview.Durations[0].Workdays != 2 ||
		len(data.preview.FixedRowIDs) != 1 || data.preview.FixedRowIDs[0] != "node:"+httpTestRecordID+":approve" {
		t.Fatalf("unexpected preview input: %+v", data.preview)
	}
	request("apply", options+`,"previewHash":"`+hash+`"}`, http.StatusOK)
	if data.apply.PreviewHash != hash || data.apply.AnchorDate != data.preview.AnchorDate || data.apply.FixedRowIDs[0] != data.preview.FixedRowIDs[0] {
		t.Fatalf("unexpected apply input: %+v", data.apply)
	}
	for _, invalid := range []string{
		`{"anchorDate":"2026-02-29","direction":"forward"}`,
		`{"anchorDate":"2026-12-04","direction":"sideways"}`,
		`{"anchorDate":"2026-12-04","direction":"forward","durations":null}`,
		`{"anchorDate":"2026-12-04","direction":"forward","durations":[{"rowId":"node:` + httpTestRecordID + `:approve","workdays":367}]}`,
		`{"anchorDate":"2026-12-04","direction":"forward","durations":[{"rowId":"record:` + httpTestTaskRecordID + `","workdays":2,"workdays":1}]}`,
		`{"anchorDate":"2026-12-04","direction":"forward","fixedRowIds":["milestone:root:delivery"]}`,
		options + `,"previewHash":"` + hash + `"}`,
	} {
		request("preview", invalid, http.StatusBadRequest)
	}
	request("apply", options+`}`, http.StatusBadRequest)
	request("apply", options+`,"previewHash":"`+strings.Repeat("z", 64)+`"}`, http.StatusBadRequest)

	const selected = `{"direction":"backward","change":{"rowId":"node:` + httpTestRecordID + `:approve","date":"2026-12-07","workdays":2}`
	request("preview", selected+`}`, http.StatusOK)
	if data.preview.AnchorDate != "" || data.preview.Direction != "backward" || data.preview.Change == nil ||
		data.preview.Change.RowID != "node:"+httpTestRecordID+":approve" || data.preview.Change.Date != "2026-12-07" ||
		data.preview.Change.Workdays == nil || *data.preview.Change.Workdays != 2 {
		t.Fatalf("unexpected activity change preview input: %+v", data.preview)
	}
	request("apply", selected+`,"previewHash":"`+hash+`"}`, http.StatusOK)
	if data.apply.PreviewHash != hash || data.apply.Change == nil || data.apply.Change.RowID != data.preview.Change.RowID {
		t.Fatalf("unexpected activity change apply input: %+v", data.apply)
	}
	request("preview", `{"direction":"forward","change":{"rowId":"record:`+httpTestTaskRecordID+`","workdays":1}}`, http.StatusOK)
	const exact = `{"direction":"backward","change":{"rowId":"node:` + httpTestRecordID + `:approve","schedule":{"startDate":"2026-12-04","dueDate":"2026-12-07","estimateMinutes":0},"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"}}`
	request("preview", exact, http.StatusOK)
	exactChange := data.preview.Change
	if exactChange == nil || exactChange.Schedule == nil || exactChange.Schedule.DueDate != "2026-12-07" ||
		exactChange.Schedule.EstimateMinutes == nil || *exactChange.Schedule.EstimateMinutes != 0 ||
		exactChange.ExpectedScheduleRevision != "1111111111111111111111111111111111111111111111111111111111111111" {
		t.Fatalf("unexpected exact schedule change: %+v", exactChange)
	}
	request("preview", `{"direction":"forward","change":{"rowId":"record:`+httpTestTaskRecordID+`","schedule":{"startDate":"2026-12-04","dueDate":"2026-12-07"},"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"}}`, http.StatusOK)
	request("preview", `{"direction":"forward","change":{"rowId":"record:`+httpTestTaskRecordID+`","workdays":3,"keepRowIds":["record:`+httpTestPeerRecordID+`","node:`+httpTestRecordID+`:approve"]}}`, http.StatusOK)
	if data.preview.Change == nil || len(data.preview.Change.KeepRowIDs) != 2 || data.preview.Change.KeepRowIDs[1] != "node:"+httpTestRecordID+":approve" {
		t.Fatalf("unexpected kept activity input: %+v", data.preview.Change)
	}
	request("preview", `{"direction":"forward","change":{"rowId":"record:`+httpTestTaskRecordID+`","date":"2026-12-04","plannedDuration":{"workdays":3}}}`, http.StatusOK)
	if duration := data.preview.Change.PlannedDuration; duration == nil || duration.Workdays == nil || *duration.Workdays != 3 {
		t.Fatalf("missing saved duration in preview: %+v", data.preview.Change)
	}
	request("preview", `{"direction":"forward","change":{"rowId":"record:`+httpTestTaskRecordID+`","plannedDuration":{}}}`, http.StatusOK)
	if duration := data.preview.Change.PlannedDuration; duration == nil || duration.Workdays != nil {
		t.Fatalf("cleared duration must be distinct from an omitted edit: %+v", data.preview.Change)
	}
	for _, invalid := range []string{
		selected + `,"anchorDate":""}`,
		selected + `,"durations":[]}`,
		selected + `,"fixedRowIds":[]}`,
		`{"direction":"forward","change":null}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `"}}`,
		`{"direction":"forward","change":{"rowId":"milestone:root:release","workdays":1}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","date":""}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","date":"2026-02-29","workdays":1}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","workdays":0}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","workdays":2,"workdays":1}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","workdays":2,"keepRowIds":null}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","workdays":2,"keepRowIds":["milestone:root:delivery"]}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","plannedDuration":null}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","plannedDuration":{"workdays":null}}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","plannedDuration":{"workdays":367}}}`,
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","plannedDuration":{"workdays":3},"workdays":2}}`,
		strings.Replace(exact, `"schedule":`, `"plannedDuration":{},"schedule":`, 1),
		strings.Replace(exact, `"schedule":`, `"workdays":1,"schedule":`, 1),
		strings.Replace(exact, `"schedule":`, `"expectedPlanRevision":0,"schedule":`, 1),
		strings.Replace(exact, `,"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"`, "", 1),
		strings.Replace(exact, `"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"`, `"expectedRecordRevision":5,"expectedPlanRevision":0`, 1),
		strings.Replace(exact, `"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"`, `"expectedScheduleRevision":123`, 1),
		strings.Replace(exact, `"expectedScheduleRevision":"1111111111111111111111111111111111111111111111111111111111111111"`, `"expectedScheduleRevision":"bad"`, 1),
		strings.Replace(exact, `"dueDate":"2026-12-07"`, `"dueDate":"2026-12-03"`, 1),
		strings.Replace(exact, `"estimateMinutes":0`, `"estimateMinutes":null`, 1),
		`{"direction":"forward","change":{"rowId":"record:` + httpTestTaskRecordID + `","date":"2026-12-04","expectedRecordRevision":1}}`,
	} {
		request("preview", invalid, http.StatusBadRequest)
	}
	const containment = `{"containNodeId":"approve"`
	request("preview", containment+`}`, http.StatusOK)
	if data.preview.ContainNodeID != "approve" || data.preview.Direction != "" || data.preview.Change != nil {
		t.Fatalf("unexpected node coverage preview input: %+v", data.preview)
	}
	request("apply", containment+`,"previewHash":"`+hash+`"}`, http.StatusOK)
	if data.apply.ContainNodeID != "approve" || data.apply.PreviewHash != hash {
		t.Fatalf("unexpected node coverage apply input: %+v", data.apply)
	}
	request("apply", containment+`}`, http.StatusBadRequest)
	for _, invalid := range []string{
		`{"containNodeId":null}`, `{"containNodeId":""}`, `{"containNodeId":"bad/id"}`,
		`{"containNodeId":"approve","containNodeId":"review"}`,
		containment + `,"direction":"forward"}`, containment + `,"anchorDate":""}`,
		containment + `,"durations":[]}`, containment + `,"fixedRowIds":[]}`,
		containment + `,"change":{"rowId":"node:` + httpTestRecordID + `:approve","workdays":1}}`,
	} {
		request("preview", invalid, http.StatusBadRequest)
	}
	const milestone = `{"milestoneNodeId":"release"`
	request("preview", milestone+`,"durations":[{"rowId":"record:`+httpTestTaskRecordID+`","workdays":2}],"fixedRowIds":["node:`+httpTestRecordID+`:approve"]}`, http.StatusOK)
	if data.preview.MilestoneNodeID != "release" || data.preview.Direction != "" || data.preview.Durations[0].Workdays != 2 || len(data.preview.FixedRowIDs) != 1 {
		t.Fatalf("unexpected milestone preview input: %+v", data.preview)
	}
	request("apply", milestone+`,"previewHash":"`+hash+`"}`, http.StatusOK)
	if data.apply.MilestoneNodeID != "release" || data.apply.PreviewHash != hash {
		t.Fatalf("unexpected milestone apply input: %+v", data.apply)
	}
	request("apply", milestone+`}`, http.StatusBadRequest)
	for _, invalid := range []string{
		`{"milestoneNodeId":null,"direction":"forward","anchorDate":"2026-12-04"}`,
		`{"milestoneNodeId":""}`, `{"milestoneNodeId":"node:` + httpTestRecordID + `:release"}`,
		milestone + `,"direction":""}`, milestone + `,"anchorDate":""}`, milestone + `,"change":null}`,
		milestone + `,"containNodeId":null}`, milestone + `,"fixedRowIds":null}`, milestone + `,"durations":null}`,
		milestone + `,"milestoneNodeId":"other"}`,
	} {
		request("preview", invalid, http.StatusBadRequest)
	}
	const applicationID = "1ba9d348-4508-4367-a4fa-25ef61fbfe9b"
	request("undo", `{"applicationId":"`+applicationID+`"}`, http.StatusOK)
	if data.projectID != "project" || data.recordID != httpTestRecordID || data.undoID != applicationID {
		t.Fatalf("unexpected undo input: %q %q %q", data.projectID, data.recordID, data.undoID)
	}
	for _, invalid := range []string{
		`{}`, `{"applicationId":"bad/id"}`, `{"applicationId":null}`,
		`{"applicationId":"applied-schedule","previewHash":"unexpected"}`,
	} {
		request("undo", invalid, http.StatusBadRequest)
	}
}
