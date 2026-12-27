package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const (
	batchTransitionPreviewPath = "/open/v1/projects/project/records/batch-transition:preview"
	batchTransitionApplyPath   = "/open/v1/projects/project/records/batch-transition:apply"
	batchTransitionTargetsPath = "/open/v1/projects/project/records/batch-transition:targets"
	batchTransitionHash        = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	batchTransitionBody        = `{"expectedConfigRevision":2,"items":[{"id":"issue","revision":"3333333333333333333333333333333333333333333333333333333333333333","status":"ready","values":{"points":5},"assigneeIds":[],"transitionValues":{"amount":9007199254740993,"note":"private answer","optional":null}},{"id":"work","revision":"7777777777777777777777777777777777777777777777777777777777777777","status":"done","transitionValues":{"files":["upload-id"]}}]`
)

type batchTransitionHTTPTestStore struct {
	applicationHTTPTestStore
	actor   testworld.Actor
	project string
	input   workitembiz.RecordBatchTransitionInput
	targets []string
	ranked  workitembiz.RecordRankInput
	preview int
	apply   int
}

func (s *batchTransitionHTTPTestStore) PreviewRecordBatchTransition(_ context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), projectID, input
	s.preview++
	return workitembiz.RecordBatchUpdatePreview{
		ConfigRevision: 2, CanApply: true, PreviewHash: batchTransitionHash,
		Items: []workitemdata.RecordBatchUpdatePreviewItem{{ID: "issue", Allowed: true}, {ID: "work", Allowed: true, WillArchive: true}},
	}, nil
}

func (s *batchTransitionHTTPTestStore) ApplyRecordBatchTransition(_ context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.WorkItemBatchResult, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), projectID, input
	s.apply++
	return workitembiz.WorkItemBatchResult{ConfigRevision: 2, Items: []workitemdata.WorkItemBatchItem{{ID: "issue", Revision: "4444444444444444444444444444444444444444444444444444444444444444"}, {ID: "work", Revision: "8888888888888888888888888888888888888888888888888888888888888888"}}}, nil
}

func (s *batchTransitionHTTPTestStore) RecordTransitionTargets(_ context.Context, actor workitembiz.Actor, projectID string, recordIDs []string) (workitembiz.RecordTransitionTargets, error) {
	s.actor, s.project, s.targets = workItemActorPrincipal(actor), projectID, recordIDs
	return workitembiz.RecordTransitionTargets{ConfigRevision: 2, Items: []workitembiz.RecordTransitionTargetItem{
		{ID: "issue", Status: "open", BatchAllowed: true, Targets: []workitembiz.RecordTransitionTarget{{Status: "done", Allowed: true, HasForm: true, RequiresForm: true}}},
		{ID: "work", Code: "record_not_found", Message: "工作项不存在", Targets: []workitembiz.RecordTransitionTarget{}}}}, nil
}

func (s *batchTransitionHTTPTestStore) RecordCapabilities(_ context.Context, actor workitembiz.Actor, projectID string, recordIDs []string) (workitembiz.RecordCapabilities, error) {
	s.actor, s.project, s.targets = workItemActorPrincipal(actor), projectID, recordIDs
	return workitembiz.RecordCapabilities{ConfigRevision: 2, Items: []workitembiz.RecordCapabilityItem{
		{ID: recordIDs[0], Actions: []string{"update"}, WritableFieldIDs: []string{"amount"}}}}, nil
}

func (s *batchTransitionHTTPTestStore) RecordAttachments(_ context.Context, actor workitembiz.Actor, projectID string, recordIDs []string) ([]workitembiz.RecordAttachments, error) {
	s.actor, s.project, s.targets = workItemActorPrincipal(actor), projectID, recordIDs
	return []workitembiz.RecordAttachments{{RecordID: recordIDs[0], Attachments: []workitembiz.RecordAttachment{
		{ID: "file", FieldID: "files", FileName: "a.png", SizeBytes: 3, ContentType: "image/png"}}}}, nil
}

func TestRecordAttachmentRoute(t *testing.T) {
	const path = "/open/v1/projects/project/records:attachments"
	data := &batchTransitionHTTPTestStore{}
	if response := serveBatchTransitionRequest(testServer(t, data), path, oauthTestAccessToken, `{"recordIds":["issue"]}`); response.Code != http.StatusForbidden || data.targets != nil {
		t.Fatalf("an application listed attachments: HTTP %d %s", response.Code, response.Body)
	}
	member := signedInTestServer(t, data)
	for _, invalid := range []string{`{}`, `{"recordIds":["issue","issue"]}`, `{"recordIds":["issue"],"limit":1}`} {
		if response := serveBatchTransitionRequest(member, path, "", invalid); response.Code != http.StatusBadRequest || data.targets != nil {
			t.Fatalf("attachments accepted %s: HTTP %d %s", invalid, response.Code, response.Body)
		}
	}
	response := serveBatchTransitionRequest(member, path, "", `{"recordIds":["issue"]}`)
	if want := `{"items":[{"recordId":"issue","attachments":[{"id":"file","fieldId":"files","fileName":"a.png","sizeBytes":3,"contentType":"image/png","uploadedAt":"0001-01-01T00:00:00Z"}]}]}`; response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("attachments: HTTP %d %s", response.Code, response.Body)
	}
}

func TestRecordCapabilityRoute(t *testing.T) {
	const path = "/open/v1/projects/project/records:capabilities"
	data := &batchTransitionHTTPTestStore{}
	if response := serveBatchTransitionRequest(testServer(t, data), path, oauthTestAccessToken, `{"recordIds":["issue"]}`); response.Code != http.StatusForbidden || data.targets != nil {
		t.Fatalf("an application read capabilities: HTTP %d %s", response.Code, response.Body)
	}
	member := signedInTestServer(t, data)
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprintf(`"item-%d"`, i)
	}
	for _, invalid := range []string{`{}`, `{"recordIds":["issue","issue"]}`, `{"recordIds":["issue"],"limit":1}`, `{"recordIds":[` + strings.Join(ids, ",") + `]}`} {
		if response := serveBatchTransitionRequest(member, path, "", invalid); response.Code != http.StatusBadRequest || data.targets != nil {
			t.Fatalf("capabilities accepted %.60s: HTTP %d %s", invalid, response.Code, response.Body)
		}
	}
	response := serveBatchTransitionRequest(member, path, "", `{"recordIds":[`+strings.Join(ids[:100], ",")+`]}`)
	if want := `{"configRevision":2,"items":[{"id":"item-0","actions":["update"],"writableFieldIds":["amount"]}]}`; response.Code != http.StatusOK ||
		len(data.targets) != 100 || strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("capabilities: HTTP %d %s", response.Code, response.Body)
	}
}

func TestRecordTransitionTargetRoute(t *testing.T) {
	data := &batchTransitionHTTPTestStore{}
	server := testServer(t, data)
	const body = `{"recordIds":["issue","work"]}`
	for _, trial := range []struct {
		token, body, contains string
		status                int
	}{
		{"", body, "unauthenticated", http.StatusUnauthorized},
		{oauthTestAccessToken, body, "application_operation_forbidden", http.StatusForbidden},
	} {
		response := serveBatchTransitionRequest(server, batchTransitionTargetsPath, trial.token, trial.body)
		if response.Code != trial.status || !strings.Contains(response.Body.String(), trial.contains) || data.targets != nil {
			t.Fatalf("targets for %q: HTTP %d %s", trial.token, response.Code, response.Body)
		}
	}
	member := signedInTestServer(t, data)
	for _, invalid := range []string{`{}`, `{"recordIds":[]}`, `{"recordIds":["issue","issue"]}`, `{"recordIds":["issue"],"status":"done"}`} {
		if response := serveBatchTransitionRequest(member, batchTransitionTargetsPath, "", invalid); response.Code != http.StatusBadRequest || data.targets != nil {
			t.Fatalf("targets accepted %s: HTTP %d %s", invalid, response.Code, response.Body)
		}
	}
	response := serveBatchTransitionRequest(member, batchTransitionTargetsPath, "", body)
	if response.Code != http.StatusOK || data.project != "project" || strings.Join(data.targets, ",") != "issue,work" ||
		!strings.Contains(response.Body.String(), `{"status":"done","allowed":true,"hasForm":true,"requiresForm":true}`) ||
		!strings.Contains(response.Body.String(), `"targets":[],"batchAllowed":false`) {
		t.Fatalf("targets: HTTP %d %s", response.Code, response.Body)
	}
}

func (s *batchTransitionHTTPTestStore) RankRecords(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordRankInput) error {
	s.project, s.ranked = projectID, input
	return nil
}

func TestRankRecordsRoute(t *testing.T) {
	const path = "/open/v1/projects/project/records:rank"
	data := &batchTransitionHTTPTestStore{}
	member := signedInTestServer(t, data)
	for _, invalid := range []string{`{}`, `{"recordIds":[],"placement":{"beforeId":"work"}}`, `{"recordIds":["issue","issue"],"placement":{"beforeId":"work"}}`,
		`{"recordIds":["issue"],"placement":{"beforeId":"work","status":"done"}}`, `{"recordIds":["issue"],"placement":{"beforeId":"work"},"revision":1}`} {
		if response := serveBatchTransitionRequest(member, path, "", invalid); response.Code != http.StatusBadRequest || data.project != "" {
			t.Fatalf("rank accepted %s: HTTP %d %s", invalid, response.Code, response.Body)
		}
	}
	const body = `{"recordIds":["issue","story"],"placement":{"afterId":"work"}}`
	if response := serveBatchTransitionRequest(testServer(t, data), path, oauthTestAccessToken, body); response.Code != http.StatusForbidden || data.project != "" {
		t.Fatalf("an application could rank: HTTP %d %s", response.Code, response.Body)
	}
	response := serveBatchTransitionRequest(member, path, "", body)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 || data.project != "project" ||
		strings.Join(data.ranked.RecordIDs, ",") != "issue,story" || data.ranked.Placement != (workitembiz.RecordPlacement{AfterID: "work"}) {
		t.Fatalf("rank: HTTP %d %s, %+v", response.Code, response.Body, data.ranked)
	}
}

func serveBatchTransitionRequest(server http.Handler, path, token, body string, keys ...string) *httptest.ResponseRecorder {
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

func TestBatchTransitionMemberRoutes(t *testing.T) {
	data := &batchTransitionHTTPTestStore{}
	server := testServer(t, data)
	preview := batchTransitionBody + `}`
	apply := batchTransitionBody + `,"previewHash":"` + batchTransitionHash + `"}`
	for path, body := range map[string]string{batchTransitionPreviewPath: preview, batchTransitionApplyPath: apply} {
		for _, denied := range []struct {
			token  string
			status int
			code   string
		}{{"", http.StatusUnauthorized, "unauthenticated"}, {oauthTestAccessToken, http.StatusForbidden, "application_operation_forbidden"}} {
			response := serveBatchTransitionRequest(server, path, denied.token, body)
			if response.Code != denied.status || !strings.Contains(response.Body.String(), denied.code) {
				t.Fatalf("%s: HTTP %d %s, want %d %s", path, response.Code, response.Body, denied.status, denied.code)
			}
		}
	}
	if data.preview != 0 || data.apply != 0 {
		t.Fatal("unauthorized requests reached storage")
	}
	response := serveBatchTransitionRequest(server, batchTransitionPreviewPath, testToken, preview)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(response.Body.String(), `"willArchive":true`) || !strings.Contains(response.Body.String(), batchTransitionHash) {
		t.Fatalf("preview returned HTTP %d %s, headers %v", response.Code, response.Body, response.Header())
	}
	if data.preview != 1 || data.actor.MemberID != "member" || data.actor.TenantID != "tenant" || data.actor.RequestID == "" ||
		data.project != "project" || data.input.ExpectedConfigRevision != 2 || data.input.PreviewHash != "" || data.input.IdempotencyKey != "" {
		t.Fatalf("preview lost principal or input: %+v %s %+v", data.actor, data.project, data.input)
	}
	items := data.input.Items
	if len(items) != 2 || items[0].ID != "issue" || items[0].Revision != "3333333333333333333333333333333333333333333333333333333333333333" || items[0].Status != "ready" ||
		items[0].AssigneeIDs == nil || string(items[0].Values["points"]) != "5" || string(items[0].TransitionValues["amount"]) != "9007199254740993" || string(items[0].TransitionValues["optional"]) != "null" ||
		items[1].ID != "work" || items[1].Revision != "7777777777777777777777777777777777777777777777777777777777777777" || items[1].Status != "done" || string(items[1].TransitionValues["files"]) != `["upload-id"]` ||
		strings.Contains(response.Body.String(), "private answer") || strings.Contains(response.Body.String(), "upload-id") {
		t.Fatalf("incorrect item inputs or preview projection: %+v, %s", items, response.Body)
	}
	response = serveBatchTransitionRequest(server, batchTransitionApplyPath, testToken, apply, "confirm.once")
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(response.Body.String(), `"revision":"8888888888888888888888888888888888888888888888888888888888888888"`) || strings.Contains(response.Body.String(), "private answer") ||
		data.apply != 1 || data.input.PreviewHash != batchTransitionHash || data.input.IdempotencyKey != "confirm.once" {
		t.Fatalf("apply returned HTTP %d %s with input %+v", response.Code, response.Body, data.input)
	}
}

func TestBatchTransitionRejectsInvalidRequests(t *testing.T) {
	data := &batchTransitionHTTPTestStore{}
	server := testServer(t, data)
	fields := make(map[string]bool, 81)
	for index := range 81 {
		fields[fmt.Sprintf("field-%d", index)] = true
	}
	tooManyFields, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	bodyForItem := func(item string) string { return `{"expectedConfigRevision":2,"items":[` + item + `]}` }
	apply := batchTransitionBody + `,"previewHash":"` + batchTransitionHash + `"}`
	for _, trial := range []struct {
		name, path, body, code string
		status                 int
		keys                   []string
	}{
		{"hash on preview", batchTransitionPreviewPath, apply, "invalid_json", 400, nil},
		{"unknown item property", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","title":"unavailable"}`), "invalid_json", 400, nil},
		{"overlap", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","values":{"note":null},"transitionValues":{"note":null}}`), "duplicate_transition_field", 400, nil},
		{"duplicate status", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"open","status":"done"}`), "invalid_json", 400, nil},
		{"null field map", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","transitionValues":null}`), "invalid_json", 400, nil},
		{"duplicate field key", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","transitionValues":{"note":null,"note":"different"}}`), "invalid_json", 400, nil},
		{"ambiguous nested key", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","transitionValues":{"group":[{"choice":"a","Choice":"b"}]}}`), "invalid_json", 400, nil},
		{"missing status", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111"}`), "invalid_record_batch_transition", 400, nil},
		{"invalid status identifier", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"ready now"}`), "invalid_record_batch_transition", 400, nil},
		{"invalid item revision", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":0,"status":"done"}`), "invalid_json", 400, nil},
		{"missing configuration revision", batchTransitionPreviewPath, `{"items":[{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done"}]}`, "invalid_record_batch_transition", 400, nil},
		{"duplicate item", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done"},{"id":"a","revision":"2222222222222222222222222222222222222222222222222222222222222222","status":"ready"}`), "invalid_record_batch_transition", 400, nil},
		{"too many items", batchTransitionPreviewPath, bodyForItem(strings.Repeat(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done"},`, 50) + `{"id":"b","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done"}`), "invalid_record_batch_transition", 400, nil},
		{"too many form fields", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","transitionValues":` + string(tooManyFields) + `}`), "invalid_fields", 400, nil},
		{"oversized body", batchTransitionPreviewPath, bodyForItem(`{"id":"a","revision":"1111111111111111111111111111111111111111111111111111111111111111","status":"done","transitionValues":{"note":"` + strings.Repeat("x", maxRecordValueJSONBody) + `"}}`), "body_too_large", 413, nil},
		{"missing confirmation", batchTransitionApplyPath, batchTransitionBody + `}`, "invalid_record_batch_preview", 409, nil},
		{"invalid confirmation", batchTransitionApplyPath, strings.Replace(apply, batchTransitionHash, strings.ToUpper(batchTransitionHash), 1), "invalid_record_batch_preview", 409, nil},
		{"duplicate idempotency header", batchTransitionApplyPath, apply, "invalid_idempotency_key", 400, []string{"one", "two"}},
	} {
		t.Run(trial.name, func(t *testing.T) {
			response := serveBatchTransitionRequest(server, trial.path, testToken, trial.body, trial.keys...)
			if response.Code != trial.status || !strings.Contains(response.Body.String(), `"code":"`+trial.code+`"`) {
				t.Fatalf("HTTP %d %s, want %d %s", response.Code, response.Body, trial.status, trial.code)
			}
		})
	}
	if data.preview != 0 || data.apply != 0 {
		t.Fatal("invalid requests reached storage")
	}
}
