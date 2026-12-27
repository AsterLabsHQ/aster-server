package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

type recordBatchTestStore struct {
	workItemTestService
	workitemquery.Reader
	preview, applied workitembiz.RecordBatchUpdateInput
	exported         workitemquery.RecordExportInput
}

func (s *recordBatchTestStore) PreviewRecordBatchUpdate(_ context.Context, _ workitembiz.Actor, _ string, input workitembiz.RecordBatchUpdateInput) (workitembiz.RecordBatchUpdatePreview, error) {
	s.preview = input
	return workitembiz.RecordBatchUpdatePreview{ConfigRevision: 2, CanApply: true, PreviewHash: strings.Repeat("a", 64)}, nil
}

func (s *recordBatchTestStore) ApplyRecordBatchUpdate(_ context.Context, _ workitembiz.Actor, _ string, input workitembiz.RecordBatchUpdateInput) (workitembiz.WorkItemBatchResult, error) {
	s.applied = input
	return workitembiz.WorkItemBatchResult{ConfigRevision: 2}, nil
}

func (s *recordBatchTestStore) ExportRecords(_ context.Context, _ workitemquery.Caller, _ string, input workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error) {
	s.exported = input
	return workitemquery.RecordExportResult{CSV: []byte("名称\n评审\n"), Count: 1}, nil
}

func TestRecordBatchOperationRoutes(t *testing.T) {
	data := &recordBatchTestStore{}
	server := signedInTestServer(t, data)
	const recordPath = "/open/v1/projects/project/records"
	const preview = recordPath + "/batch-update:preview"
	const apply = recordPath + "/batch-update:apply"
	const export = recordPath + ":export"
	const change = `{"expectedConfigRevision":2,"items":[{"id":"issue","revision":"3333333333333333333333333333333333333333333333333333333333333333"}],"schedule":{},"values":{"notes":{"set":null}},"assigneeIds":{"set":[]}`
	row := func(changes string) string {
		return `{"expectedConfigRevision":2,"items":[{"id":"issue","revision":"` + strings.Repeat("3", 64) + `",` + changes + `}]}`
	}
	for _, trial := range []struct {
		path, body, contains string
		status               int
	}{
		{preview, row(`"title":"新标题","values":{"notes":{"set":null}},"assigneeIds":{"set":[]},"schedule":{"dueDate":"2026-12-31"}`), `"canApply":true`, http.StatusOK},
		{preview, row(`"values":{"notes":null,"notes":"ignored"}`), `invalid_json`, http.StatusBadRequest},
		{preview, row(`"schedule":{"dueDate":"2026-12-31","unknown":1}`), `invalid_json`, http.StatusBadRequest},
		{preview, row(`"values":{"notes":"text"}`), "invalid_json", http.StatusBadRequest},
		{preview, row(`"assigneeIds":[]`), "invalid_json", http.StatusBadRequest},
		{preview, row(`"values":{"notes":{"remove":[]}}`), "invalid_record_batch_update", http.StatusBadRequest},
		{preview, row(`"values":{"notes":{"add":["a"],"remove":["a"]}}`), "invalid_record_batch_update", http.StatusBadRequest},
		{preview, row(`"values":{"notes":{"set":null,"remove":["a"]}}`), "invalid_record_batch_update", http.StatusBadRequest},
		{preview, row(`"values":{"notes":{"set":null,"set":1}}`), "invalid_json", http.StatusBadRequest},
		{preview, row(`"assigneeIds":{"add":null}`), "invalid_json", http.StatusBadRequest},
		{preview, row(`"sprintId":null`), "canApply", http.StatusOK},
		{preview, change + `}`, `"canApply":true`, http.StatusOK},
		{apply, change + `,"previewHash":"` + strings.Repeat("a", 64) + `"}`, `"configRevision":2`, http.StatusOK},
		{preview, change + `,"previewHash":"unused"}`, `invalid_json`, http.StatusBadRequest},
		{preview, `{"items":[{"id":"a","revision":"3333333333333333333333333333333333333333333333333333333333333333","status":"done"}],"schedule":{}}`, `invalid_json`, http.StatusBadRequest},
		{preview, `{"items":[{"id":"a","revision":"3333333333333333333333333333333333333333333333333333333333333333"}],"values":{"notes":null,"notes":"ignored"}}`, `invalid_json`, http.StatusBadRequest},
		{export, `{"recordIds":["issue"],"omitUnavailable":true,"columns":["__title"]}`, "名称\n评审\n", http.StatusOK},
		{export, `{"recordIds":[]}`, `invalid_json`, http.StatusBadRequest},
		{export, `{"recordIds":["issue"],"query":{}}`, `invalid_json`, http.StatusBadRequest},
		{export, `{"query":{},"omitUnavailable":true}`, `invalid_json`, http.StatusBadRequest},
		{export, `{"query":{"cursor":""}}`, `invalid_json`, http.StatusBadRequest},
		{export, `{"query":{"sort":"created_asc","formulaSort":{"fieldId":"score","direction":"asc"}}}`, `invalid_json`, http.StatusBadRequest},
		{export, `{"query":{"formulaSort":{"fieldId":"score","direction":"asc","direction":"desc"}}}`, `invalid_json`, http.StatusBadRequest},
	} {
		request := httptest.NewRequest(http.MethodPost, trial.path, strings.NewReader(trial.body))
		request.Header.Set("Content-Type", "application/json")
		if trial.path == apply {
			request.Header.Set("Idempotency-Key", "once")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != trial.status || !strings.Contains(response.Body.String(), trial.contains) {
			t.Fatalf("%s %s: HTTP %d %s, want %d containing %q", trial.path, trial.body, response.Code, response.Body, trial.status, trial.contains)
		}
		if trial.path == export && trial.status == http.StatusOK &&
			(response.Header().Get("Content-Type") != "text/csv; charset=utf-8" || response.Header().Get("X-Exported-Records") != "1" ||
				response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Content-Disposition") != `attachment; filename="work-items.csv"`) {
			t.Fatalf("unexpected export response headers: %v", response.Header())
		}
	}
	if len(data.preview.Items) != 1 || data.preview.Items[0].Revision != "3333333333333333333333333333333333333333333333333333333333333333" || data.preview.AssigneeIDs == nil ||
		data.preview.Schedule == nil || string(data.preview.Values["notes"].Set) != "null" || data.preview.IdempotencyKey != "" || data.applied.IdempotencyKey != "once" {
		t.Fatalf("batch inputs lost: preview %+v, apply %+v", data.preview, data.applied)
	}
	if !data.exported.OmitUnavailable || len(data.exported.RecordIDs) != 1 || data.exported.RecordIDs[0] != "issue" {
		t.Fatalf("export input lost: %+v", data.exported)
	}
	request := httptest.NewRequest(http.MethodPost, export, strings.NewReader(
		`{"query":{"viewId":"portfolio","businessLineFilter":{"includeUnassigned":true},"formulaSort":{"fieldId":"score","direction":"asc"},"filter":{"fieldId":"score","operator":"is_set"}}}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if query := data.exported.Query; response.Code != http.StatusOK || query == nil || query.ViewID != "portfolio" ||
		query.BusinessLineFilter == nil || !query.BusinessLineFilter.IncludeUnassigned || query.FormulaSort == nil ||
		query.FormulaSort.FieldID != "score" || query.FormulaSort.Direction != "asc" || query.Filter == nil || query.Filter.Operator != "is_set" {
		t.Fatalf("business line and formula export query was not forwarded: %+v, HTTP %d %s", data.exported, response.Code, response.Body)
	}
}
