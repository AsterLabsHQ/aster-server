// Package attachmentfixture runs a real local filestore for integration tests.
package attachmentfixture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/filestore"
)

const ContentType = "application/octet-stream"

func Open(t *testing.T, now func() time.Time) *filestore.Local {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	const path = "/files/"
	store, err := filestore.NewLocal(filestore.LocalConfig{
		Directory: t.TempDir(), BaseURL: server.URL + path, SigningKey: bytes.Repeat([]byte{0x58}, 32), Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		server.Close()
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	mux.Handle(path, store)
	return store
}

func WorkItemOption(t *testing.T) workitem.Option {
	t.Helper()
	return workitem.WithFileStore(Open(t, nil))
}

func Input(name string, content []byte) workitem.WorkItemAttachmentUploadInput {
	sum := sha256.Sum256(content)
	return workitem.WorkItemAttachmentUploadInput{
		FileName: name, ContentType: ContentType, SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(sum[:]),
	}
}

func Upload(t *testing.T, service *workitem.Service, actor workitem.Actor, projectID, name string, content []byte) workitem.WorkItemAttachment {
	t.Helper()
	input := Input(name, content)
	upload, err := service.InitiateWorkItemAttachment(t.Context(), actor, projectID, input)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := Request(t, http.MethodPut, upload.Upload, bytes.NewReader(content)); status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("PUT attachment returned HTTP %d: %s", status, body)
	}
	attachment, err := service.ConfirmWorkItemAttachment(t.Context(), actor, projectID, upload.Attachment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if attachment.ID != upload.Attachment.ID || attachment.FileName != name || attachment.ContentType != ContentType ||
		attachment.SizeBytes != input.SizeBytes || attachment.SHA256 != input.SHA256 ||
		time.Until(attachment.ExpiresAt) < 23*time.Hour || time.Until(attachment.ExpiresAt) > 25*time.Hour {
		t.Fatalf("unexpected confirmed attachment: %+v", attachment)
	}
	return attachment
}

func Download(t *testing.T, signed filestore.SignedRequest) []byte {
	t.Helper()
	status, content := Request(t, http.MethodGet, signed, nil)
	if status != http.StatusOK {
		t.Fatalf("GET attachment returned HTTP %d: %s", status, content)
	}
	return content
}

func Request(t *testing.T, method string, signed filestore.SignedRequest, body io.Reader) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, signed.URL, body)
	if err != nil {
		t.Fatalf("create signed request: %T", err)
	}
	for key, value := range signed.Headers {
		request.Header.Set(key, value)
	}
	client := http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("send signed request: %T", err)
	}
	defer response.Body.Close()
	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, content
}
