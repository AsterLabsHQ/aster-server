package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/files"
	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

const uploadHTTPID = "01961409-0ed9-720a-902a-100000000002"

const uploadDigest = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

type fileHTTPStore struct {
	workitembiz.Repo
	actor                        workitembiz.Actor
	projectID, key, id, recordID string
	input                        files.CreateInput
	signed                       []files.PartInput
	completed                    []files.CompletedPart
	created                      int
	canceled                     bool
}

func (s *fileHTTPStore) CreateFileUpload(_ context.Context, actor workitembiz.Actor, projectID string, input files.CreateInput, key string) (files.Upload, error) {
	s.created++
	s.actor, s.projectID, s.input, s.key = actor, projectID, input, key
	switch key {
	case "conflict":
		return files.Upload{}, errs.Conflict("idempotency_conflict", "another file")
	case "offline":
		return files.Upload{}, errs.New(503, "multipart_unavailable", "do not expose provider details")
	}
	return files.Upload{ID: uploadHTTPID, State: "opening", FileName: input.FileName}, nil
}

func (s *fileHTTPStore) GetFileUpload(_ context.Context, _ workitembiz.Actor, _, id string) (files.Upload, error) {
	s.id = id
	return files.Upload{ID: id, State: "uploading", Parts: []filestore.Part{{Number: 1, ETag: "abc"}}}, nil
}

func (s *fileHTTPStore) SignFileUploadParts(_ context.Context, _ workitembiz.Actor, _, id string, parts []files.PartInput) ([]files.SignedPart, error) {
	s.id, s.signed = id, parts
	return []files.SignedPart{{Number: 1, Upload: filestore.SignedRequest{URL: "https://files.example.test/part"}}}, nil
}

func (s *fileHTTPStore) CompleteFileUpload(_ context.Context, _ workitembiz.Actor, _, id string, parts []files.CompletedPart) (files.Upload, error) {
	s.id, s.completed = id, parts
	return files.Upload{ID: id, State: "sealing"}, nil
}

func (s *fileHTTPStore) CancelFileUpload(_ context.Context, _ workitembiz.Actor, _, id string) error {
	s.id, s.canceled = id, true
	return nil
}

func (s *fileHTTPStore) DownloadWorkItemAttachment(_ context.Context, _ workitembiz.Actor, _, recordID, id string) (workitembiz.WorkItemAttachmentDownload, error) {
	s.id, s.recordID = id, recordID
	if id == httpTestRecordID {
		return workitembiz.WorkItemAttachmentDownload{}, errs.New(503, "attachment_storage_unavailable", "provider details")
	}
	return workitembiz.WorkItemAttachmentDownload{
		Attachment: workitembiz.WorkItemAttachment{ID: id, FileName: "spec.txt", SizeBytes: 3, SHA256: uploadDigest},
		Download:   filestore.SignedRequest{URL: "https://files.example.test/get"},
		Preview:    &filestore.SignedRequest{URL: "https://files.example.test/show"},
	}, nil
}

func TestWorkItemAttachmentHTTPContract(t *testing.T) {
	data := &fileHTTPStore{}
	server := signedInTestServer(t, data)
	const base = "/open/v1/projects/project/"
	const create = base + "file-uploads"
	const upload = create + "/" + uploadHTTPID
	const meta = `"fileName":"美术 评审.txt","sizeBytes":3,"sha256":"` + uploadDigest + `"`
	const body = "{" + meta + "}"
	call := func(method, path, mediaType, body, key string, status int, want string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if mediaType != "" {
			req.Header.Set("Content-Type", mediaType)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp := httptest.NewRecorder()
		server.ServeHTTP(resp, req)
		if resp.Code != status || !strings.Contains(resp.Body.String(), want) || (status < 300 && resp.Header().Get("Cache-Control") != "no-store") {
			t.Fatalf("%s %s: got %d %s %v, want %d %q", method, path, resp.Code, resp.Body, resp.Header(), status, want)
		}
		return resp.Body.String()
	}
	const mime = "application/json"
	for _, path := range []string{base + "attachments", base + "attachments/" + uploadHTTPID + ":confirm"} {
		call("POST", path, mime, body, "", 404, "")
	}
	call("POST", create, "application/octet-stream", "abc", "k", 415, "unsupported_media_type")
	call("POST", create, mime, body, "", 400, "invalid_idempotency_key")
	call("POST", create, mime, `{"content":"abc"}`, "k", 400, "invalid_json")
	call("POST", create, mime, `{"sizeBytes":1,"sizeBytes":2}`, "k", 400, "invalid_json")
	call("POST", create+":batch", mime, `{"items":[{"clientId":"dup","idempotencyKey":"a"},{"clientId":"dup","idempotencyKey":"b"}]}`, "", 400, "invalid_upload_batch")
	call("POST", upload+":sign-parts", mime, `{"parts":[{"number":1,"number":2}]}`, "", 400, "invalid_json")
	call("POST", upload+":complete", mime, `{"parts":[{"number":1,"etag":null}]}`, "", 400, "invalid_json")
	call("POST", upload+":complete", mime, `{"parts":[{"number":1,"etag":"abc","sha256":"x"}]}`, "", 400, "invalid_json")
	call("DELETE", upload, mime, "{}", "", 400, "unexpected_request_body")
	call("GET", upload+"?user=other", "", "", "", 400, "invalid_query")
	if data.created != 0 || data.canceled || data.signed != nil || data.completed != nil {
		t.Fatal("invalid request reached service")
	}
	call("POST", create, mime, body, "create-1", 202, `"state":"opening"`)
	if data.actor.MemberID() != "member" || data.actor.RequestID == "" || data.projectID != "project" || data.key != "create-1" ||
		data.input.FileName != "美术 评审.txt" || data.input.SizeBytes != 3 || data.input.SHA256 != uploadDigest {
		t.Fatalf("unexpected reservation %+v", data)
	}
	if value := call("POST", create, mime, body, "offline", 503, "multipart_unavailable"); strings.Contains(value, "provider details") {
		t.Fatal("leaked provider details")
	}
	const batch = `{"items":[{"clientId":"a","idempotencyKey":"conflict",` + meta + `},{"clientId":"b","idempotencyKey":"ok",` + meta + `}]}`
	payload := call("POST", create+":batch", mime, batch, "", 200, "idempotency_conflict")
	var result struct {
		Items []struct {
			ClientID string `json:"clientId"`
			Upload   *files.Upload
			Error    *httperr.ResponseBody
		}
	}
	if json.Unmarshal([]byte(payload), &result) != nil || len(result.Items) != 2 || result.Items[0].ClientID != "a" || result.Items[0].Upload != nil ||
		result.Items[0].Error == nil || result.Items[1].ClientID != "b" || result.Items[1].Upload == nil || result.Items[1].Upload.ID != uploadHTTPID || result.Items[1].Error != nil {
		t.Fatalf("unexpected per-file results %s", payload)
	}
	call("POST", upload+":sign-parts", mime, `{"parts":[{"number":1,"sha256":"`+uploadDigest+`"}]}`, "", 200, "https://files.example.test/part")
	if data.id != uploadHTTPID || len(data.signed) != 1 || data.signed[0].SHA256 != uploadDigest {
		t.Fatal("signing input not forwarded")
	}
	call("GET", upload, "", "", "", 200, `"etag":"abc"`)
	call("POST", upload+":complete", mime, `{"parts":[{"number":1,"etag":"abc"}]}`, "", 202, `"state":"sealing"`)
	if len(data.completed) != 1 || data.completed[0].ETag != "abc" {
		t.Fatal("manifest not forwarded")
	}
	call("DELETE", upload, "", "", "", 204, "")
	if !data.canceled {
		t.Fatal("upload was not canceled")
	}
	download := call("GET", base+"records/"+httpTestRecordID+"/attachments/"+uploadHTTPID, "", "", "", 200, "https://files.example.test/get")
	var grant map[string]any
	if data.recordID != httpTestRecordID || data.id != uploadHTTPID || json.Unmarshal([]byte(download), &grant) != nil || len(grant) != 6 || grant["preview"] == nil || grant["sha256"] != uploadDigest || grant["id"] != uploadHTTPID || grant["download"] == nil {
		t.Fatalf("unexpected attachment metadata %s", download)
	}
	call("GET", base+"records/"+httpTestRecordID+"/attachments/"+httpTestRecordID, "", "", "", 503, "multipart_unavailable")
}
