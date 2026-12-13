package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

type recordBatchLifecycleTestStore struct {
	applicationHTTPTestStore
	actor   testworld.Actor
	project string
	input   workitembiz.RecordBatchLifecycleInput
	calls   int
	missing bool
}

const (
	recordBatchLifecyclePreviewPath = "/open/v1/projects/project/records/batch-lifecycle:preview"
	recordBatchLifecycleApplyPath   = "/open/v1/projects/project/records/batch-lifecycle:apply"
	recordBatchLifecycleBody        = `{"action":"restore","expectedConfigRevision":2,"items":[{"id":"issue","revision":"3333333333333333333333333333333333333333333333333333333333333333"}]`
	recordBatchLifecycleHash        = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func (s *recordBatchLifecycleTestStore) PreviewRecordBatchLifecycle(_ context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecyclePreview, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), projectID, input
	s.calls++
	if s.missing {
		return workitembiz.RecordBatchLifecyclePreview{
			Action: input.Action, ConfigRevision: input.ExpectedConfigRevision,
			Items: []workitemdata.RecordBatchLifecyclePreviewItem{{ID: "issue", Code: "record_not_found"}},
		}, nil
	}
	return workitembiz.RecordBatchLifecyclePreview{
		Action: input.Action, ConfigRevision: 2, CanApply: true,
		Items:          []workitemdata.RecordBatchLifecyclePreviewItem{{ID: "issue", Allowed: true}},
		PreviewHash:    recordBatchLifecycleHash,
		ExecutionOrder: []string{"issue"},
	}, nil
}

func (s *recordBatchLifecycleTestStore) ApplyRecordBatchLifecycle(_ context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecycleResult, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), projectID, input
	s.calls++
	if s.missing {
		return workitembiz.RecordBatchLifecycleResult{}, &errs.Error{Code: "record_not_found", Status: http.StatusNotFound}
	}
	return workitembiz.RecordBatchLifecycleResult{
		Action: input.Action, ConfigRevision: 2, Items: []workitemdata.WorkItemBatchItem{{ID: "issue", Revision: "4444444444444444444444444444444444444444444444444444444444444444"}},
	}, nil
}

func serveRecordBatchLifecycleRequest(server http.Handler, path, token, body string, keys ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	for _, key := range keys {
		request.Header.Add("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	return response
}

func TestRecordBatchLifecycleMemberRoutes(t *testing.T) {
	for _, action := range []string{"archive", "restore", "delete", "recover"} {
		t.Run(action, func(t *testing.T) { testRecordBatchLifecycleMemberRoutes(t, action) })
	}
}

func testRecordBatchLifecycleMemberRoutes(t *testing.T, action string) {
	t.Helper()
	data := &recordBatchLifecycleTestStore{}
	server := testServer(t, data)
	input := strings.Replace(recordBatchLifecycleBody, `"restore"`, `"`+action+`"`, 1)
	body := input + "}"
	apply := input + `,"previewHash":"` + recordBatchLifecycleHash + `"}`
	for _, trial := range []struct {
		path, token, body string
		code              int
		contains          string
	}{
		{recordBatchLifecyclePreviewPath, "", body, http.StatusUnauthorized, "unauthenticated"},
		{recordBatchLifecycleApplyPath, "", apply, http.StatusUnauthorized, "unauthenticated"},
		{recordBatchLifecyclePreviewPath, oauthTestAccessToken, body, http.StatusForbidden, "application_operation_forbidden"},
		{recordBatchLifecycleApplyPath, oauthTestAccessToken, apply, http.StatusForbidden, "application_operation_forbidden"},
		{recordBatchLifecyclePreviewPath, testToken, body, http.StatusOK, `"executionOrder":["issue"]`},
		{recordBatchLifecycleApplyPath, testToken, apply, http.StatusOK, `"revision":"4444444444444444444444444444444444444444444444444444444444444444"`},
	} {
		var keys []string
		if trial.code == http.StatusOK && trial.path == recordBatchLifecycleApplyPath {
			keys = []string{"confirm.once"}
		}
		response := serveRecordBatchLifecycleRequest(server, trial.path, trial.token, trial.body, keys...)
		if response.Code != trial.code || !strings.Contains(response.Body.String(), trial.contains) ||
			response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s: HTTP %d %s with %v, want %d containing %q", trial.path, response.Code, response.Body, response.Header(), trial.code, trial.contains)
		}
		if trial.code == http.StatusOK {
			if data.actor.MemberID != "member" || data.actor.TenantID != "tenant" || data.actor.RequestID == "" ||
				data.project != "project" || data.input.Action != action || data.input.ExpectedConfigRevision != 2 ||
				!slices.Equal(data.input.Items, []workitemdata.WorkItemBatchItem{{ID: "issue", Revision: "3333333333333333333333333333333333333333333333333333333333333333"}}) {
				t.Fatalf("principal and lifecycle request were not forwarded: %+v %s %+v", data.actor, data.project, data.input)
			}
			if trial.path == recordBatchLifecyclePreviewPath && (data.input.IdempotencyKey != "" || data.input.PreviewHash != "" ||
				!strings.Contains(response.Body.String(), recordBatchLifecycleHash)) {
				t.Fatalf("unexpected preview request or response: %+v, %s", data.input, response.Body)
			}
			if trial.path == recordBatchLifecycleApplyPath && (data.input.IdempotencyKey != "confirm.once" || data.input.PreviewHash != recordBatchLifecycleHash) {
				t.Fatalf("confirmation request lost hash or idempotency key: %+v", data.input)
			}
			if !strings.Contains(response.Body.String(), `"action":"`+action+`"`) {
				t.Fatalf("the response did not preserve the requested action: %s", response.Body)
			}
		}
	}
	if data.calls != 2 {
		t.Fatalf("expected two store calls, got %d", data.calls)
	}
	withoutKey := serveRecordBatchLifecycleRequest(server, recordBatchLifecycleApplyPath, testToken, apply)
	if withoutKey.Code != http.StatusOK || data.input.IdempotencyKey != "" || data.calls != 3 {
		t.Fatalf("apply without optional key: HTTP %d %s, calls %d, input %+v", withoutKey.Code, withoutKey.Body, data.calls, data.input)
	}
}

func TestRecordBatchLifecycleRejectsInvalidRequests(t *testing.T) {
	data := &recordBatchLifecycleTestStore{}
	server := testServer(t, data)
	validApply := recordBatchLifecycleBody + `,"previewHash":"` + recordBatchLifecycleHash + `"}`
	for _, trial := range []struct {
		name, path, body, code string
		status                 int
		keys                   []string
	}{
		{"preview confirmation", recordBatchLifecyclePreviewPath, validApply, "invalid_json", http.StatusBadRequest, nil},
		{"unknown item property", recordBatchLifecyclePreviewPath, `{"action":"archive","expectedConfigRevision":2,"items":[{"id":"a","revision":"2222222222222222222222222222222222222222222222222222222222222222","status":"done"}]}`, "invalid_json", http.StatusBadRequest, nil},
		{"duplicate revision", recordBatchLifecyclePreviewPath, `{"action":"archive","expectedConfigRevision":2,"items":[{"id":"a","revision":"2222222222222222222222222222222222222222222222222222222222222222","revision":"3333333333333333333333333333333333333333333333333333333333333333"}]}`, "invalid_json", http.StatusBadRequest, nil},
		{"null items", recordBatchLifecyclePreviewPath, `{"action":"archive","expectedConfigRevision":2,"items":null}`, "invalid_json", http.StatusBadRequest, nil},
		{"unknown action", recordBatchLifecyclePreviewPath, strings.Replace(recordBatchLifecycleBody, "restore", "purge", 1) + "}", "invalid_record_batch_lifecycle", http.StatusBadRequest, nil},
		{"case-variant action", recordBatchLifecyclePreviewPath, strings.Replace(recordBatchLifecycleBody, "restore", "Delete", 1) + "}", "invalid_record_batch_lifecycle", http.StatusBadRequest, nil},
		{"zero config revision", recordBatchLifecyclePreviewPath, strings.Replace(recordBatchLifecycleBody, `"expectedConfigRevision":2`, `"expectedConfigRevision":0`, 1) + "}", "invalid_record_batch_lifecycle", http.StatusBadRequest, nil},
		{"zero item revision", recordBatchLifecyclePreviewPath, strings.Replace(recordBatchLifecycleBody, `"revision":"3333333333333333333333333333333333333333333333333333333333333333"`, `"revision":0`, 1) + "}", "invalid_json", http.StatusBadRequest, nil},
		{"duplicate IDs", recordBatchLifecyclePreviewPath, `{"action":"archive","expectedConfigRevision":2,"items":[{"id":"a","revision":"2222222222222222222222222222222222222222222222222222222222222222"},{"id":"a","revision":"3333333333333333333333333333333333333333333333333333333333333333"}]}`, "invalid_record_batch_lifecycle", http.StatusBadRequest, nil},
		{"empty items", recordBatchLifecyclePreviewPath, `{"action":"archive","expectedConfigRevision":2,"items":[]}`, "invalid_record_batch_lifecycle", http.StatusBadRequest, nil},
		{"missing confirmation", recordBatchLifecycleApplyPath, recordBatchLifecycleBody + "}", "invalid_record_batch_lifecycle_preview", http.StatusConflict, nil},
		{"wrong hash case", recordBatchLifecycleApplyPath, strings.Replace(validApply, recordBatchLifecycleHash, strings.ToUpper(recordBatchLifecycleHash), 1), "invalid_record_batch_lifecycle_preview", http.StatusConflict, nil},
		{"multiple keys", recordBatchLifecycleApplyPath, validApply, "invalid_idempotency_key", http.StatusBadRequest, []string{"one", "two"}},
	} {
		t.Run(trial.name, func(t *testing.T) {
			response := serveRecordBatchLifecycleRequest(server, trial.path, testToken, trial.body, trial.keys...)
			if response.Code != trial.status || !strings.Contains(response.Body.String(), `"code":"`+trial.code+`"`) {
				t.Fatalf("HTTP %d %s, want %d %s", response.Code, response.Body, trial.status, trial.code)
			}
		})
	}
	if data.calls != 0 {
		t.Fatalf("invalid requests reached storage %d times", data.calls)
	}
}

func TestRecordBatchLifecycleHidesUnavailableRecycleItems(t *testing.T) {
	for _, action := range []string{"delete", "recover"} {
		t.Run(action, func(t *testing.T) {
			data := &recordBatchLifecycleTestStore{missing: true}
			server := testServer(t, data)
			input := strings.Replace(recordBatchLifecycleBody, `"restore"`, `"`+action+`"`, 1)
			preview := serveRecordBatchLifecycleRequest(server, recordBatchLifecyclePreviewPath, testToken, input+"}")
			if output := preview.Body.String(); preview.Code != http.StatusOK || !strings.Contains(output, `"code":"record_not_found"`) ||
				!strings.Contains(output, `"canApply":false`) || strings.Contains(output, `"previewHash"`) {
				t.Fatalf("unexpected unavailable-item preview: HTTP %d %s", preview.Code, output)
			}
			apply := serveRecordBatchLifecycleRequest(server, recordBatchLifecycleApplyPath, testToken,
				input+`,"previewHash":"`+recordBatchLifecycleHash+`"}`)
			if apply.Code != http.StatusNotFound || !strings.Contains(apply.Body.String(), `"code":"record_not_found"`) || data.calls != 2 {
				t.Fatalf("unexpected unavailable-item apply: HTTP %d %s", apply.Code, apply.Body)
			}
		})
	}
}
