package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

type crossSpaceCandidatePreviewTestStore struct {
	crossSpaceTestService
	path  [3]string
	input crossspacemodel.CrossSpaceFieldCandidateQueryInput
}

func (s *crossSpaceCandidatePreviewTestStore) CrossSpaceFieldCandidates(_ context.Context, _ authz.Subject, _ string, projectID, typeID, fieldID string, input crossspacemodel.CrossSpaceFieldCandidateQueryInput) (crossspacemodel.CrossSpaceCandidatePage, error) {
	s.path = [3]string{projectID, typeID, fieldID}
	s.input = input
	return crossspacemodel.CrossSpaceCandidatePage{Items: []crossspacemodel.CrossSpaceRecordEndpoint{}}, nil
}

func TestCrossSpaceFieldCandidatePreviewTransport(t *testing.T) {
	storage := &crossSpaceCandidatePreviewTestStore{}
	server := signedInTestServer(t, storage)
	request := httptest.NewRequest(http.MethodPost,
		"/open/v1/projects/project-a/record-types/issue/cross-space-fields/batch/candidates",
		strings.NewReader(`{"sourceValues":{"channel":["web"],"release":null},"sourceLinks":{"roadmap":[{"projectId":"roadmap-project","recordId":"roadmap-a"}]},"workflowId":"deliver","businessLineId":"mobile","sourceTitle":"Draft","limit":2}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("candidate preview returned %d: %s", response.Code, response.Body)
	}
	if storage.path != [3]string{"project-a", "issue", "batch"} || storage.input.WorkflowID != "deliver" || storage.input.BusinessLineID != "mobile" ||
		storage.input.SourceTitle != "Draft" || storage.input.Limit != 2 || string(storage.input.SourceValues["channel"]) != `["web"]` ||
		string(storage.input.SourceValues["release"]) != "null" {
		t.Fatalf("unexpected candidate preview input: %v %+v", storage.path, storage.input)
	}
	if linked := storage.input.SourceLinks["roadmap"]; len(linked) != 1 || linked[0].ProjectID != "roadmap-project" || linked[0].RecordID != "roadmap-a" {
		t.Fatalf("unexpected preview links: %+v", storage.input.SourceLinks)
	}
}

func TestCrossSpaceFieldHTTPValidation(t *testing.T) {
	server := signedInTestServer(t, &crossSpaceHTTPTestStore{})
	const project = "/open/v1/projects/project-a"
	const candidates = project + "/record-types/issue/cross-space-fields/batch/candidates"
	const bindings = project + "/cross-space-field-bindings"
	const records = project + "/records"
	const links = records + "/" + httpTestRecordID + "/cross-space-links"
	cases := []struct {
		method, path, body, code string
	}{
		{http.MethodGet, candidates + "?workflowId=work&workflowId=other", "", "invalid_query"},
		{http.MethodGet, candidates + "?workflowId=", "", "invalid_workflow_id"},
		{http.MethodGet, candidates + "?businessLineId=", "", "invalid_business_line"},
		{http.MethodGet, candidates + "?sourceTitle=one&sourceTitle=two", "", "invalid_query"},
		{http.MethodGet, candidates + "?relationId=unexpected", "", "invalid_query"},
		{http.MethodGet, candidates + "?limit=101", "", "invalid_limit"},
		{http.MethodPost, candidates + "?limit=10", `{}`, "invalid_query"},
		{http.MethodPost, candidates, `{"sourceValues":{"channel":true}}`, "invalid_json"},
		{http.MethodPost, candidates, `{"sourceValues":{"channel":[null]}}`, "invalid_json"},
		{http.MethodPost, candidates, `{"sourceValues":{"channel":"a","channel":"b"}}`, "invalid_json"},
		{http.MethodPost, candidates, `{"sourceLinks":{"roadmap":[{"projectId":"other","recordId":"a","recordId":"b"}]}}`, "invalid_json"},
		{http.MethodPost, candidates, `{"sourceLinks":{"roadmap":null}}`, "invalid_json"},
		{http.MethodPost, candidates, `{"limit":0}`, "invalid_limit"},
		{http.MethodPost, candidates, `{"workflowId":""}`, "invalid_workflow_id"},
		{http.MethodPost, candidates, `{"businessLineId":""}`, "invalid_business_line"},
		{http.MethodPut, bindings, `{"bindings":[]}`, "invalid_cross_space_field_bindings"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[null]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldID":"batch","relationId":"related","candidateScope":{}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{}},{"typeId":"task","fieldId":"batch","relationId":"other"}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":null}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"titleContains":"iOS","titleContains":"Android"}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"byBusinessLine":[{"businessLineId":"mobile","unknown":true}]}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"byBusinessLine":[{"businessLineId":"mobile","fieldConditions":[{"fieldId":"channel","kind":"select","operator":"eq","value":"web","unknown":true}]}]}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"bySourceField":[{"id":"mobile","when":null,"titleContains":"iOS"}]}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"bySourceField":[{"id":"mobile","when":[{"fieldId":"channel","kind":"select","operator":"eq","value":"ios","value":"web"}],"titleContains":"iOS"}]}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"bySourceField":[{"id":"mobile","when":[],"byBusinessLine":[]}]}}]}`, "invalid_json"},
		{http.MethodPut, bindings, `{"expectedRevision":0,"bindings":[{"typeId":"issue","fieldId":"batch","relationId":"related","candidateScope":{"sharedPath":{"sourceRelationId":"hop-a","targetRelationId":"hop-b","viaId":"unstable"}}}]}`, "invalid_json"},
		{http.MethodPost, records, `{"typeId":"issue","title":"Example","crossSpaceFieldValues":{"batch":null}}`, "invalid_json"},
		{http.MethodPost, records, `{"typeId":"issue","title":"Example","crossSpaceFieldValues":{"batch":[{"projectId":"other","recordId":"batch-a","recordId":"batch-b"}]}}`, "invalid_json"},
		{http.MethodPost, records, `{"typeId":"issue","title":"Example","expectedCrossSpaceFieldBindingsRevision":-1}`, "invalid_revision"},
		{http.MethodPost, links, `{"relationId":"related","targetProjectId":"peer","targetRecordId":"batch-a","field":{"fieldId":"batch","expectedConfigRevision":1}}`, "invalid_json"},
		{http.MethodPost, links, `{"relationId":"related","targetProjectId":"peer","targetRecordId":"batch-a","field":{"fieldId":"batch","expectedConfigRevision":0,"expectedCrossSpaceFieldBindingsRevision":1}}`, "invalid_cross_space_field_guard"},
		{http.MethodDelete, links + "/link-a?fieldId=batch", "", "invalid_cross_space_field_guard"},
		{http.MethodDelete, links + "/link-a?fieldId=batch&expectedConfigRevision=1&expectedCrossSpaceFieldBindingsRevision=-1", "", "invalid_cross_space_field_guard"},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s %s returned %d: %s", tc.method, tc.path, response.Code, response.Body)
		}
	}
}
