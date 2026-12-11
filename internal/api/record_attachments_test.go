package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workitemapi "ones.local/backend/internal/api/workitem"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/filestore"
)

type workItemAttachmentHTTPStore struct {
	workitemapi.Service
	actor     domainworkitem.Actor
	projectID string
	recordID  string
	fileID    string
	input     domainworkitem.WorkItemAttachmentUploadInput
	uploads   int
	confirms  int
}

func (s *workItemAttachmentHTTPStore) InitiateWorkItemAttachment(_ context.Context, actor domainworkitem.Actor, projectID string, input domainworkitem.WorkItemAttachmentUploadInput) (domainworkitem.WorkItemAttachmentUpload, error) {
	s.actor, s.projectID, s.input = actor, projectID, input
	s.uploads++
	return domainworkitem.WorkItemAttachmentUpload{
		Attachment: domainworkitem.WorkItemAttachment{ID: "file", FileName: input.FileName},
		Upload:     filestore.SignedRequest{URL: "https://objects.example.test/put", Headers: map[string]string{"If-None-Match": "*"}},
	}, nil
}

func (s *workItemAttachmentHTTPStore) ConfirmWorkItemAttachment(_ context.Context, actor domainworkitem.Actor, projectID, fileID string) (domainworkitem.WorkItemAttachment, error) {
	s.actor, s.projectID, s.fileID = actor, projectID, fileID
	s.confirms++
	return domainworkitem.WorkItemAttachment{ID: fileID, FileName: s.input.FileName}, nil
}

func (s *workItemAttachmentHTTPStore) DownloadWorkItemAttachment(_ context.Context, actor domainworkitem.Actor, projectID, recordID, fileID string) (domainworkitem.WorkItemAttachmentDownload, error) {
	s.actor, s.projectID, s.recordID, s.fileID = actor, projectID, recordID, fileID
	return domainworkitem.WorkItemAttachmentDownload{
		Attachment: domainworkitem.WorkItemAttachment{ID: fileID, FileName: s.input.FileName},
		Download:   filestore.SignedRequest{URL: "https://objects.example.test/get"},
	}, nil
}

func TestWorkItemAttachmentHTTPContract(t *testing.T) {
	data := &workItemAttachmentHTTPStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/attachments"
	const confirm = path + "/file:confirm"
	const download = "/open/v1/projects/project/records/" + httpTestRecordID + "/attachments/file"
	const fileName = "需求 评审.txt"
	const checksum = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	call := func(method, path, mediaType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", mediaType)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	for _, tc := range []struct {
		name, path, mediaType, body, code string
		status                            int
	}{
		{"binary upload rejected", path, "application/octet-stream", "abc", "unsupported_media_type", 415},
		{"unknown metadata rejected", path, "application/json", `{"content":"abc"}`, "invalid_json", 400},
		{"duplicate metadata rejected", path, "application/json", `{"sizeBytes":1,"sizeBytes":2}`, "invalid_json", 400},
		{"confirmation body rejected", confirm, "application/json", `{}`, "unexpected_request_body", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := call(http.MethodPost, tc.path, tc.mediaType, tc.body)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) || data.uploads != 0 || data.confirms != 0 {
				t.Fatalf("unexpected response %d %s, upload=%d confirm=%d", response.Code, response.Body, data.uploads, data.confirms)
			}
		})
	}

	response := call(http.MethodPost, path, "application/json", `{"fileName":"`+fileName+`","contentType":"text/plain","sizeBytes":3,"sha256":"`+checksum+`"}`)
	var issued map[string]json.RawMessage
	if response.Code != http.StatusCreated || response.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(response.Body.Bytes(), &issued) != nil || !strings.Contains(string(issued["upload"]), `"url":"https://objects.example.test/put"`) ||
		data.uploads != 1 || data.actor.MemberID() != "member" || data.actor.RequestID == "" || data.projectID != "project" ||
		data.input.FileName != fileName || data.input.ContentType != "text/plain" || data.input.SizeBytes != 3 || data.input.SHA256 != checksum {
		t.Fatalf("unexpected reservation response %d %s", response.Code, response.Body)
	}
	response = call(http.MethodPost, confirm, "", "")
	if response.Code != http.StatusOK || data.confirms != 1 || data.fileID != "file" || !strings.Contains(response.Body.String(), `"id":"file"`) {
		t.Fatalf("unexpected confirmation response %d %s", response.Code, response.Body)
	}
	response = call(http.MethodGet, download, "", "")
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		data.recordID != httpTestRecordID || data.fileID != "file" ||
		!strings.Contains(response.Body.String(), `"download":{"url":"https://objects.example.test/get"`) {
		t.Fatalf("unexpected download grant response %d %s", response.Code, response.Body)
	}
}
