package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	workitemapi "ones.local/backend/internal/api/workitem"
	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/platform/media"
	"ones.local/backend/internal/workitemkit"
)

type versionHTTPStore struct {
	workitemapi.Service
}

func (s *versionHTTPStore) AppendRecordVersion(_ context.Context, _ domain.Actor, _, recordID string, input workitemkit.VersionInput, key string) (domain.RecordVersion, error) {
	return domain.RecordVersion{Kind: "record_version", RecordID: recordID, VersionID: uploadHTTPID, VersionNo: 1, Description: input.Description + "-" + key}, nil
}

func (s *versionHTTPStore) RecordVersions(_ context.Context, _ domain.Actor, _, recordID string, input domain.RecordPageQuery) (domain.RecordVersionPage, error) {
	return domain.RecordVersionPage{Items: []domain.RecordVersion{{RecordID: recordID}}, NextCursor: input.Cursor + "-next"}, nil
}

func (s *versionHTTPStore) RecordVersion(_ context.Context, _ domain.Actor, _, recordID, versionID string) (domain.RecordVersion, error) {
	return domain.RecordVersion{RecordID: recordID, VersionID: versionID}, nil
}

func (s *versionHTTPStore) RecordVersionMedia(_ context.Context, _ domain.Actor, _, _, _, run string) (media.Preview, error) {
	return media.Preview{RunID: run, State: "queued"}, nil
}

func (s *versionHTTPStore) RecordVersionFrames(_ context.Context, _ domain.Actor, _, _, _, _ string, first, count int) ([]media.Frame, error) {
	return []media.Frame{{Number: first + count - 1}}, nil
}

func (s *versionHTTPStore) PreviewRecordVersion(_ context.Context, _ domain.Actor, _, _, _, run, name string) (media.Link, error) {
	return media.Link{URL: "https://signed.example/" + run + "/" + name}, nil
}

func (s *versionHTTPStore) DownloadRecordVersion(_ context.Context, _ domain.Actor, _, _, versionID string) (filestore.SignedRequest, error) {
	return filestore.SignedRequest{URL: "https://signed.example/original/" + versionID}, nil
}

func (s *versionHTTPStore) RetryRecordVersion(_ context.Context, _ domain.Actor, _, _, _, run string) (string, error) {
	return run + "-next", nil
}

func TestRecordVersionHTTPContract(t *testing.T) {
	server := signedInTestServer(t, &versionHTTPStore{})
	const collection = "/open/v1/projects/project/records/" + httpTestRecordID + "/versions"
	const version = collection + "/" + uploadHTTPID
	const upload = `{"uploadId":"` + uploadHTTPID + `","description":"art"}`
	for _, test := range []struct {
		method, path, body, key string
		code                    int
		want                    string
	}{
		{"POST", collection, upload, "", 400, "invalid_idempotency_key"},
		{"POST", collection, `{"revision":"old","uploadId":"` + uploadHTTPID + `"}`, "key", 400, "invalid_json"},
		{"POST", collection, upload, "key", 201, `"description":"art-key"`},
		{"GET", collection + "?limit=2&cursor=from", "", "", 200, `"nextCursor":"from-next"`},
		{"GET", version, "", "", 200, `"versionId":"` + uploadHTTPID + `"`},
		{"GET", version + "/media?runId=current", "", "", 200, `"runId":"current"`},
		{"GET", version + "/media?runId=a&runId=b", "", "", 400, "invalid_query"},
		{"GET", version + "/frames?first=x&count=1&runId=r", "", "", 400, "invalid_frame_window"},
		{"GET", version + "/frames?first=71&count=2&runId=r", "", "", 200, `"number":72`},
		{"POST", version + ":preview", `{"runId":"r","name":"thumb.png","fileId":"foreign"}`, "", 400, "invalid_json"},
		{"POST", version + ":preview", `{"runId":"r","name":"thumb.png"}`, "", 200, "https://signed.example/r/thumb.png"},
		{"POST", version + ":download", `{}`, "", 400, "unexpected_request_body"},
		{"POST", version + ":download", "", "", 200, "https://signed.example/original/" + uploadHTTPID},
		{"POST", version + ":retry", `{"runId":"r","recipe":"other"}`, "", 400, "invalid_json"},
		{"POST", version + ":retry", `{"runId":"r"}`, "", 202, `"runId":"r-next"`},
	} {
		req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		if test.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if test.key != "" {
			req.Header.Set("Idempotency-Key", test.key)
		}
		resp := httptest.NewRecorder()
		server.ServeHTTP(resp, req)
		if resp.Code != test.code || !strings.Contains(resp.Body.String(), test.want) || resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: got %d %s %v, want %d containing %q", test.method, test.path, resp.Code, resp.Body, resp.Header(), test.code, test.want)
		}
	}
}
