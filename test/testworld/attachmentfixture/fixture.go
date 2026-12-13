// Package attachmentfixture drives the real upload commands and job worker
// against an in-memory multipart store with a loopback HTTP data plane.
package attachmentfixture

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/files"
	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	filesdata "github.com/AsterLabsHQ/aster-server/internal/data/files"
	filestoredata "github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func Input(name string, content []byte) files.CreateInput {
	return files.CreateInput{FileName: name, SizeBytes: int64(len(content)), SHA256: digest(content)}
}

func (s *Store) WorkItemOption() workitem.Option {
	return workitem.WithFileStore(s)
}

// Upload waits for the actual verification job. No fixture bypasses the actor,
// project, digest, or quota checks by writing directly into the upload tables.
func Upload(t *testing.T, db *sql.DB, store filestoredata.Store, service *workitem.Service, actor workitembiz.Actor,
	projectID, name string, content []byte,
) workitembiz.WorkItemAttachment {
	t.Helper()
	ctx := t.Context()
	input := Input(name, content)
	upload, err := service.CreateFileUpload(ctx, actor, projectID, input, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	await := func(state string) {
		t.Helper()
		for range 20 {
			if upload.State == state {
				return
			}
			worked, err := (filesdata.Client{Store: store}).RunNext(ctx, db)
			if err != nil || !worked {
				t.Fatalf("waiting for %s in state %s (%s): worked=%t err=%v", state, upload.State, upload.FailureCode, worked, err)
			}
			upload, err = service.GetFileUpload(ctx, actor, projectID, upload.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Fatalf("upload never reached %s, last state=%s", state, upload.State)
	}
	await("uploading")
	var completed []files.CompletedPart
	for offset := 0; offset < len(content); {
		end := min(len(content), offset+int(upload.PartBytes))
		chunk := content[offset:end]
		number := len(completed) + 1
		signed, err := service.SignFileUploadParts(ctx, actor, projectID, upload.ID, []files.PartInput{{Number: number, SHA256: digest(chunk)}})
		if err != nil || len(signed) != 1 || signed[0].Number != number {
			t.Fatalf("sign part %d: %v", number, err)
		}
		tag := Put(t, signed[0].Upload, chunk)
		completed = append(completed, files.CompletedPart{Number: number, ETag: tag})
		offset = end
	}
	upload, err = service.CompleteFileUpload(ctx, actor, projectID, upload.ID, completed)
	if err != nil {
		t.Fatal(err)
	}
	await("verified")
	if upload.FileName != name || upload.SizeBytes != input.SizeBytes || upload.SHA256 != input.SHA256 ||
		time.Until(upload.ExpiresAt) < 23*time.Hour || time.Until(upload.ExpiresAt) > 25*time.Hour {
		t.Fatalf("unexpected verified upload: %+v", upload)
	}
	return workitembiz.WorkItemAttachment{ID: upload.ID, FileName: name, SizeBytes: input.SizeBytes, SHA256: input.SHA256}
}

func Put(t *testing.T, signed filestore.SignedRequest, content []byte) string {
	t.Helper()
	response := send(t, http.MethodPut, signed, bytes.NewReader(content))
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("ETag") == "" {
		t.Fatalf("upload part returned HTTP %d or no ETag", response.StatusCode)
	}
	return response.Header.Get("ETag")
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
	response := send(t, method, signed, body)
	defer response.Body.Close()
	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, content
}

func send(t *testing.T, method string, signed filestore.SignedRequest, body io.Reader) *http.Response {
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
	return response
}
