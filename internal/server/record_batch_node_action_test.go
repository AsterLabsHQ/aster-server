package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

const (
	batchNodePreviewPath = "/open/v1/projects/project/records/batch-node-action:preview"
	batchNodeApplyPath   = "/open/v1/projects/project/records/batch-node-action:apply"
)

type batchNodeActionHTTPTestStore struct {
	applicationHTTPTestStore
	actor   testworld.Actor
	project string
	input   workitembiz.RecordBatchNodeActionInput
	preview int
	apply   int
}

func (s *batchNodeActionHTTPTestStore) PreviewRecordNodeIntentBatch(_ context.Context, actor workitembiz.Actor, projectID string,
	input workitembiz.RecordBatchNodeActionInput,
) (workitembiz.RecordBatchUpdatePreview, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), projectID, input
	s.preview++
	return workitembiz.RecordBatchUpdatePreview{ConfigRevision: 2, CanApply: true, PreviewHash: batchTransitionHash,
		Items: []workitemdata.RecordBatchUpdatePreviewItem{{ID: "issue", Allowed: true}, {ID: "task", Allowed: true}}}, nil
}

func (s *batchNodeActionHTTPTestStore) EnqueueRecordNodeIntentBatch(_ context.Context, actor workitembiz.Actor, projectID string,
	input workitembiz.RecordBatchNodeActionInput,
) (workitembiz.RecordNodeIntentReceipt, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), projectID, input
	s.apply++
	return fixtureNodeIntentReceipt(), nil
}

func TestBatchNodeActionMemberRoutes(t *testing.T) {
	data := &batchNodeActionHTTPTestStore{}
	server := testServer(t, data)
	const body = `{"expectedConfigRevision":2,"items":[{"id":"issue","nodeId":"verify","revision":"3333333333333333333333333333333333333333333333333333333333333333","attempt":2,"action":"confirm","values":{"answer":"private answer","amount":9007199254740993,"optional":null}},{"id":"task","nodeId":"review","revision":"7777777777777777777777777777777777777777777777777777777777777777","attempt":1,"action":"return","targetNodeId":"prepare","reason":"private return reason"}]`
	preview := body + `}`
	apply := body + `,"previewHash":"` + batchTransitionHash + `"}`
	verify := func(path, token, body string, status int, code string, keys ...string) string {
		t.Helper()
		res := serveBatchTransitionRequest(server, path, token, body, keys...)
		if res.Code != status || res.Header().Get("Cache-Control") != "no-store" ||
			(code != "" && !strings.Contains(res.Body.String(), `"code":"`+code+`"`)) {
			t.Fatalf("%s returned HTTP %d %s, want %d %s with no-store", path, res.Code, res.Body, status, code)
		}
		return res.Body.String()
	}
	verify(batchNodePreviewPath, "", preview, http.StatusUnauthorized, "unauthenticated")
	verify(batchNodeApplyPath, oauthTestAccessToken, apply, http.StatusForbidden, "application_operation_forbidden")
	if data.preview != 0 || data.apply != 0 {
		t.Fatal("unauthorized node actions reached storage")
	}
	result := verify(batchNodePreviewPath, testToken, preview, http.StatusOK, "")
	items := data.input.Items
	if data.preview != 1 || data.project != "project" || data.actor.MemberID != "member" || data.actor.TenantID != "tenant" || data.actor.RequestID == "" ||
		data.input.ExpectedConfigRevision != 2 || !strings.Contains(result, batchTransitionHash) || strings.Contains(result, "private") || len(items) != 2 ||
		items[0].ID != "issue" || items[0].NodeID != "verify" || items[0].Revision != "3333333333333333333333333333333333333333333333333333333333333333" || items[0].Attempt != 2 || items[0].Action != "confirm" ||
		string(items[0].Values["amount"]) != "9007199254740993" || string(items[0].Values["optional"]) != "null" ||
		items[1].ID != "task" || items[1].NodeID != "review" || items[1].Revision != "7777777777777777777777777777777777777777777777777777777777777777" || items[1].Attempt != 1 ||
		items[1].Action != "return" || items[1].TargetNodeID != "prepare" || items[1].Reason != "private return reason" {
		t.Fatalf("preview lost its typed commands or exposed private input: actor=%+v input=%+v body=%s", data.actor, data.input, result)
	}
	result = verify(batchNodeApplyPath, testToken, apply, http.StatusAccepted, "", "nodes.once")
	if data.apply != 1 || data.input.PreviewHash != batchTransitionHash || data.input.IdempotencyKey != "nodes.once" ||
		!strings.Contains(result, `"acceptedAt"`) || !strings.Contains(result, `"expiresAt"`) ||
		strings.Contains(result, `"state"`) || strings.Contains(result, `"items"`) || strings.Contains(result, "private") {
		t.Fatalf("apply lost its validation data or exposed private input: input=%+v body=%s", data.input, result)
	}
}

func TestBatchNodeActionRejectsInvalidRequests(t *testing.T) {
	data := &batchNodeActionHTTPTestStore{}
	server := testServer(t, data)
	fields := make(map[string]bool, 81)
	for i := range 81 {
		fields[fmt.Sprintf("field-%d", i)] = true
	}
	large, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	const item = `{"id":"a","nodeId":"check","revision":"1111111111111111111111111111111111111111111111111111111111111111","attempt":1,"action":"confirm"`
	body := func(items, extra string) string {
		return `{"expectedConfigRevision":2,"items":[` + items + `]` + extra + `}`
	}
	const hash = `,"previewHash":"` + batchTransitionHash + `"`
	for _, tc := range []struct {
		name, path, body, code string
		status                 int
		keys                   []string
	}{
		{"duplicate node", batchNodePreviewPath, body(item+`,"nodeId":"other"}`, ""), "invalid_json", 400, nil},
		{"unknown item member", batchNodePreviewPath, body(item+`,"status":"done"}`, ""), "invalid_json", 400, nil},
		{"unknown request member", batchNodePreviewPath, body(item+`}`, `,"status":"done"`), "invalid_json", 400, nil},
		{"duplicate form key", batchNodePreviewPath, body(item+`,"values":{"answer":null,"answer":"x"}}`, ""), "invalid_json", 400, nil},
		{"null form", batchNodePreviewPath, body(item+`,"values":null}`, ""), "invalid_json", 400, nil},
		{"too many form fields", batchNodePreviewPath, body(item+`,"values":`+string(large)+`}`, ""), "invalid_fields", 400, nil},
		{"numeric revision", batchNodePreviewPath, body(strings.Replace(item, `"1111111111111111111111111111111111111111111111111111111111111111"`, "1", 1)+`}`, ""), "invalid_json", 400, nil},
		{"invalid attempt", batchNodePreviewPath, body(strings.Replace(item, `"attempt":1`, `"attempt":0`, 1)+`}`, ""), "invalid_node_action", 400, nil},
		{"missing node", batchNodePreviewPath, body(strings.Replace(item, `"nodeId":"check",`, "", 1)+`}`, ""), "invalid_record_batch_node_action", 400, nil},
		{"confirm omits return target", batchNodePreviewPath, body(item+`,"targetNodeId":""}`, ""), "invalid_json", 400, nil},
		{"confirm omits reason", batchNodePreviewPath, body(item+`,"reason":" "}`, ""), "invalid_json", 400, nil},
		{"override is unsupported", batchNodePreviewPath, body(strings.Replace(item, `"confirm"`, `"override_confirm"`, 1)+`,"reason":"override"}`, ""), "invalid_record_batch_node_action", 400, nil},
		{"return needs reason", batchNodePreviewPath, body(strings.Replace(item, `"confirm"`, `"return"`, 1)+`,"targetNodeId":"prepare"}`, ""), "invalid_node_return", 400, nil},
		{"return reason cannot be blank", batchNodePreviewPath, body(strings.Replace(item, `"confirm"`, `"return"`, 1)+`,"targetNodeId":"prepare","reason":" "}`, ""), "invalid_node_return", 400, nil},
		{"return cannot carry values", batchNodePreviewPath, body(strings.Replace(item, `"confirm"`, `"return"`, 1)+`,"targetNodeId":"prepare","reason":"redo","values":{}}`, ""), "invalid_node_return", 400, nil},
		{"duplicate work item across nodes", batchNodePreviewPath, body(item+`},`+strings.Replace(item, `"check"`, `"other"`, 1)+`}`, ""), "invalid_record_batch_node_action", 400, nil},
		{"too many work items", batchNodePreviewPath, body(strings.Repeat(item+`},`, 50)+item+`}`, ""), "invalid_record_batch_node_action", 400, nil},
		{"preview hash on preview", batchNodePreviewPath, body(item+`}`, hash), "invalid_json", 400, nil},
		{"missing apply preview hash", batchNodeApplyPath, body(item+`}`, ""), "invalid_record_batch_preview", 409, nil},
		{"duplicate idempotency header", batchNodeApplyPath, body(item+`}`, hash), "invalid_idempotency_key", 400, []string{"one", "two"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := serveBatchTransitionRequest(server, tc.path, testToken, tc.body, tc.keys...)
			if res.Code != tc.status || !strings.Contains(res.Body.String(), `"code":"`+tc.code+`"`) {
				t.Fatalf("HTTP %d %s, want %d %s", res.Code, res.Body, tc.status, tc.code)
			}
		})
	}
	if data.preview != 0 || data.apply != 0 {
		t.Fatal("invalid node action requests reached storage")
	}
}
