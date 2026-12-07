package api

import (
	"bytes"
	"context"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	workitemapi "ones.local/backend/internal/api/workitem"
	domainworkitem "ones.local/backend/internal/domain/workitem"
)

type workItemAttachmentHTTPStore struct {
	Store
	workitemapi.Service
	actor     domainworkitem.Actor
	projectID string
	recordID  string
	fileID    string
	fileName  string
	content   []byte
	uploads   int
}

func (s *workItemAttachmentHTTPStore) UploadWorkItemAttachment(_ context.Context, actor domainworkitem.Actor, projectID, fileName string, content []byte) (domainworkitem.WorkItemAttachment, error) {
	s.actor, s.projectID, s.fileName, s.content = actor, projectID, fileName, content
	s.uploads++
	return domainworkitem.WorkItemAttachment{ID: "file", FileName: fileName, SizeBytes: int64(len(content)), ExpiresAt: time.Unix(1000, 0).UTC()}, nil
}

func (s *workItemAttachmentHTTPStore) DownloadWorkItemAttachment(_ context.Context, actor domainworkitem.Actor, projectID, recordID, fileID string) (domainworkitem.WorkItemAttachment, []byte, error) {
	s.actor, s.projectID, s.recordID, s.fileID = actor, projectID, recordID, fileID
	return domainworkitem.WorkItemAttachment{ID: fileID, FileName: s.fileName}, s.content, nil
}

func TestWorkItemAttachmentHTTPContract(t *testing.T) {
	data := &workItemAttachmentHTTPStore{}
	server := signedInTestServer(t, data)
	const path = "/open/v1/projects/project/attachments?fileName="
	for _, tc := range []struct {
		name        string
		path        string
		mediaType   string
		chunked     bool
		body        []byte
		status      int
		messageCode string
	}{
		{name: "one file name", path: path + "a.txt&fileName=b.txt", mediaType: workitemapi.AttachmentMediaType, status: 400, messageCode: "invalid_attachment_filename"},
		{name: "binary type", path: path + "a.txt", mediaType: "text/plain", status: 415, messageCode: "unsupported_media_type"},
		{name: "known oversize", path: path + "a.txt", mediaType: workitemapi.AttachmentMediaType, body: make([]byte, domainworkitem.MaxWorkItemAttachmentBytes+1), status: 413, messageCode: "body_too_large"},
		{name: "streamed oversize", path: path + "a.txt", mediaType: workitemapi.AttachmentMediaType, chunked: true, body: make([]byte, domainworkitem.MaxWorkItemAttachmentBytes+1), status: 413, messageCode: "body_too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
			if tc.chunked {
				request.ContentLength = -1
			}
			request.Header.Set("Content-Type", tc.mediaType)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.messageCode) || data.uploads != 0 {
				t.Fatalf("invalid upload returned %d %s, store calls: %d", response.Code, response.Body, data.uploads)
			}
		})
	}

	fileName := "需求 评审.txt"
	content := []byte{0, 0xff, 0x0a, 0x7f}
	upload := httptest.NewRequest(http.MethodPost, path+url.QueryEscape(fileName), bytes.NewReader(content))
	upload.Header.Set("Content-Type", workitemapi.AttachmentMediaType)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, upload)
	if response.Code != 201 || !strings.Contains(response.Body.String(), `"id":"file"`) || data.uploads != 1 ||
		data.actor.MemberID() != "member" || data.actor.RequestID == "" || data.projectID != "project" || data.fileName != fileName || !bytes.Equal(data.content, content) {
		t.Fatalf("upload returned %d %s or lost request data", response.Code, response.Body)
	}

	download := httptest.NewRequest(http.MethodGet, "/open/v1/projects/project/records/"+httpTestRecordID+"/attachments/file", nil)
	response = httptest.NewRecorder()
	server.ServeHTTP(response, download)
	headers := response.Result().Header
	disposition, params, err := mime.ParseMediaType(headers.Get("Content-Disposition"))
	if response.Code != 200 || !bytes.Equal(response.Body.Bytes(), content) || headers.Get("Content-Type") != workitemapi.AttachmentMediaType ||
		headers.Get("Cache-Control") != "no-store" || headers.Get("X-Content-Type-Options") != "nosniff" ||
		err != nil || disposition != "attachment" || params["filename"] != fileName || data.recordID != httpTestRecordID || data.fileID != "file" {
		t.Fatalf("download returned %d with unexpected headers or data: %v", response.Code, headers)
	}
}
