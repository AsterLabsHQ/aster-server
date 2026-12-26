package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// recordBatchHTTPTestStore keeps the last request of a background batch.
type recordBatchHTTPTestStore struct {
	applicationHTTPTestStore
	workitemquery.ProjectReader
	input    *workitembiz.RecordBatchInput
	calls    []string
	handover workitembiz.MemberHandoverInput
}

func (s *recordBatchHTTPTestStore) CreateRecordBatch(_ context.Context, _ workitembiz.Actor, _ string, input workitembiz.RecordBatchInput) (workitembiz.RecordBatch, error) {
	s.input = &input
	return workitembiz.RecordBatch{ID: httpTestRecordID, Action: input.Action, Status: "queued", TotalItems: len(input.Items)}, nil
}

func (s *recordBatchHTTPTestStore) RecordBatches(_ context.Context, _ workitembiz.Actor, projectID string) (workitembiz.RecordBatchList, error) {
	s.calls = append(s.calls, "list "+projectID)
	return workitembiz.RecordBatchList{Items: []workitembiz.RecordBatch{}}, nil
}

func (s *recordBatchHTTPTestStore) RecordBatch(_ context.Context, _ workitembiz.Actor, _, batchID string) (workitembiz.RecordBatch, error) {
	s.calls = append(s.calls, "get "+batchID)
	return workitembiz.RecordBatch{}, nil
}

func (s *recordBatchHTTPTestStore) RecordBatchRejections(_ context.Context, _ workitembiz.Actor, _, batchID string) (workitembiz.RecordBatchRejectionList, error) {
	s.calls = append(s.calls, "rejections "+batchID)
	return workitembiz.RecordBatchRejectionList{}, nil
}

func (s *recordBatchHTTPTestStore) CancelRecordBatch(_ context.Context, _ workitembiz.Actor, _, batchID string) (workitembiz.RecordBatch, error) {
	s.calls = append(s.calls, "cancel "+batchID)
	return workitembiz.RecordBatch{}, nil
}

func TestRecordBatchRoutes(t *testing.T) {
	const path = "/open/v1/projects/project/record-batches"
	const items = `"expectedConfigRevision":2,"items":[{"id":"` + httpTestRecordID + `","revision":"` + batchTransitionHash + `"}]`
	data := &recordBatchHTTPTestStore{}
	if response := serveBatchTransitionRequest(testServer(t, data), path, oauthTestAccessToken, `{"action":"archive",`+items+`}`); response.Code != http.StatusForbidden || data.input != nil {
		t.Fatalf("an application started a batch: HTTP %d %s", response.Code, response.Body)
	}
	member := signedInTestServer(t, data)
	for body, status := range map[string]int{
		`{"action":"update",` + items + `,"values":{"amount":9007199254740993},"assigneeIds":[],"schedule":{"dueDate":"2027-01-29"}}`: http.StatusAccepted,
		`{"action":"transition",` + items + `,"status":"done","transitionValues":{"note":null}}`:                                      http.StatusAccepted,
		`{"action":"delete",` + items + `}`:                                                    http.StatusAccepted,
		`{"action":"delete",` + items + `,"previewHash":"x"}`:                                  http.StatusBadRequest,
		`{"action":"update",` + items + `,"schedule":{"end":"2027-01-29"}}`:                    http.StatusBadRequest,
		`{"action":"update",` + items + `,"action":"delete"}`:                                  http.StatusBadRequest,
		`{"action":"delete","expectedConfigRevision":2,"items":[{"id":"issue","status":"x"}]}`: http.StatusBadRequest,
	} {
		data.input = nil
		response := serveBatchTransitionRequest(member, path, "", body)
		if response.Code != status || (data.input != nil) != (status == http.StatusAccepted) {
			t.Errorf("%s got %d %s", body, response.Code, response.Body)
			continue
		}
		if data.input == nil {
			continue
		}
		if data.input.ExpectedConfigRevision != 2 || len(data.input.Items) != 1 || !strings.Contains(response.Body.String(), `"totalItems":1`) {
			t.Errorf("%s was read as %+v and answered %s", body, data.input, response.Body)
		}
		if data.input.Action == "update" && (string(data.input.Values["amount"]) != "9007199254740993" || data.input.AssigneeIDs == nil || data.input.Schedule.DueDate != "2027-01-29") {
			t.Errorf("the changes were read as %+v", data.input.RecordBatchChanges)
		}
	}
	for _, call := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, path, http.StatusOK},
		{http.MethodGet, path + "/" + httpTestRecordID, http.StatusOK},
		{http.MethodGet, path + "/" + httpTestRecordID + "/rejections", http.StatusOK},
		{http.MethodPost, path + "/" + httpTestRecordID + ":cancel", http.StatusOK},
		{http.MethodGet, path + "?limit=1", http.StatusBadRequest},
		{http.MethodGet, path + "/not-a-uuid", http.StatusBadRequest},
	} {
		response := httptest.NewRecorder()
		member.ServeHTTP(response, httptest.NewRequest(call.method, call.path, nil))
		if response.Code != call.status {
			t.Errorf("%s %s got %d %s", call.method, call.path, response.Code, response.Body)
		}
	}
	if want := []string{"list project", "get " + httpTestRecordID, "rejections " + httpTestRecordID, "cancel " + httpTestRecordID}; !slices.Equal(data.calls, want) {
		t.Errorf("calls %v", data.calls)
	}
}

func (s *recordBatchHTTPTestStore) PreviewMemberHandover(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput) (workitemquery.MemberHandoverPreview, error) {
	s.calls = append(s.calls, "preview "+projectID)
	s.handover = input
	return workitemquery.MemberHandoverPreview{PreviewHash: batchTransitionHash, Rejections: []workitembiz.RecordBatchRejection{}}, nil
}

func (s *recordBatchHTTPTestStore) CreateMemberHandover(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput) (workitembiz.RecordBatch, error) {
	s.calls = append(s.calls, "submit "+projectID)
	s.handover = input
	return workitembiz.RecordBatch{ID: httpTestRecordID, Action: "update", Handover: true, Status: "queued", TotalItems: 1}, nil
}

func TestMemberHandoverRoutes(t *testing.T) {
	const path = "/open/v1/projects/project/member-handovers"
	const selection = `"memberId":"zhou","successorId":"chen","typeIds":["story"],"kinds":["roles","nodeOwners"]`
	const preview = "{" + selection + "}"
	const create = "{" + selection + `,"previewHash":"` + batchTransitionHash + `"}`
	data := &recordBatchHTTPTestStore{}
	app := testServer(t, data)
	for endpoint, body := range map[string]string{path: create, path + ":preview": preview} {
		if response := serveBatchTransitionRequest(app, endpoint, oauthTestAccessToken, body); response.Code != http.StatusForbidden {
			t.Fatalf("application admitted to %s: %d %s", endpoint, response.Code, response.Body)
		}
	}
	member := signedInTestServer(t, data)
	for _, body := range []string{create, `{"memberId":null}`, "{" + selection + `,"memberId":"other"}`, "{" + selection + `,"items":[]}`} {
		if response := serveBatchTransitionRequest(member, path+":preview", "", body); response.Code != http.StatusBadRequest {
			t.Errorf("preview admitted %s: %d %s", body, response.Code, response.Body)
		}
	}
	response := serveBatchTransitionRequest(member, path+":preview", "", preview)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(response.Body.String(), batchTransitionHash) || data.handover.MemberID != "zhou" ||
		data.handover.SuccessorID != "chen" || !slices.Equal(data.handover.Kinds, []string{"roles", "nodeOwners"}) ||
		!slices.Equal(data.handover.TypeIDs, []string{"story"}) {
		t.Fatalf("preview %+v: %d %s", data.handover, response.Code, response.Body)
	}
	response = serveBatchTransitionRequest(member, path, "", create)
	if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), `"handover":true`) ||
		data.handover.PreviewHash != batchTransitionHash || !slices.Equal(data.calls, []string{"preview project", "submit project"}) {
		t.Fatalf("handover %+v: %d %s", data.calls, response.Code, response.Body)
	}
}
