//go:build minio

package filestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

// loseCompletionResponse lets the actual MinIO request commit, then simulates
// a client timeout before any success status is observed by the SDK.
type loseCompletionResponse struct{ s3.HTTPClient }

func (c loseCompletionResponse) Do(r *http.Request) (*http.Response, error) {
	resp, err := c.HTTPClient.Do(r)
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	return nil, context.DeadlineExceeded
}

func TestMinIOAttachmentContract(t *testing.T) {
	endpoint := os.Getenv("ONES_FILESTORE_TEST_S3_ENDPOINT")
	accessKey := os.Getenv("ONES_FILESTORE_TEST_S3_ACCESS_KEY")
	secretKey := os.Getenv("ONES_FILESTORE_TEST_S3_SECRET_KEY")
	if endpoint == "" || accessKey == "" || secretKey == "" {
		t.Fatal("set ONES_FILESTORE_TEST_S3_ENDPOINT, ONES_FILESTORE_TEST_S3_ACCESS_KEY and ONES_FILESTORE_TEST_S3_SECRET_KEY for a disposable MinIO instance")
	}
	bucket := fmt.Sprintf("aster-filestore-%d", time.Now().UnixNano())
	store, err := NewS3(t.Context(), S3Config{
		Region: "us-east-1", Bucket: bucket, PathStyle: true, Endpoint: endpoint,
		AccessKeyID: accessKey, SecretAccessKey: secretKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatal(err)
	}
	const key = "files/tenant/project/source/upload"
	ctx := t.Context()
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if ids, err := store.ListUploads(cleanup, key); err == nil {
			for _, id := range ids {
				if err := store.Abort(cleanup, key, id); err != nil {
					t.Error(err)
				}
			}
		}
		if err := store.Delete(cleanup, key); err != nil {
			t.Error(err)
		}
		if _, err := store.client.DeleteBucket(cleanup, &s3.DeleteBucketInput{Bucket: aws.String(bucket)}); err != nil {
			t.Error(err)
		}
	})

	t.Run("derived", func(t *testing.T) {
		ctx := t.Context()
		const body = "0123456789"
		second := mediaTestRoot + "preview-v1/2/00000000000000000000000000000002/proxy.mp4"
		t.Cleanup(func() {
			if err := store.DeleteDerived(context.Background(), mediaTestRoot); err != nil {
				t.Error(err)
			}
		})
		for _, name := range []string{mediaTestKey, mediaTestKey, second} {
			if err := store.PutDerived(ctx, name, strings.NewReader(body), int64(len(body)), digestHex(body)); err != nil {
				t.Fatal(err)
			}
		}
		const bad = "0987654321"
		if err := store.PutDerived(ctx, mediaTestKey, strings.NewReader(bad), int64(len(bad)), digestHex(bad)); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
			t.Fatalf("changed replay: %v", err)
		}
		link, err := store.SignDerived(ctx, mediaTestKey, "image/png")
		if err != nil {
			t.Fatal(err)
		}
		code, headers, data := minioRequest(t, http.MethodGet, link, "")
		if code != 200 || string(data) != body || headers.Get("Content-Type") != "image/png" || headers.Get("Content-Disposition") != "inline" || headers.Get("Cache-Control") != privateNoStore {
			t.Fatalf("derived download %d %v", code, headers)
		}
		frame, err := store.OpenDerived(ctx, mediaTestKey, 2, 3)
		if err != nil {
			t.Fatal(err)
		}
		part, err := io.ReadAll(frame)
		frame.Close()
		if err != nil || string(part) != "234" {
			t.Fatalf("frame range: %q %v", part, err)
		}
		for range 2 {
			if err := store.DeleteDerived(ctx, mediaTestAttempt); err != nil {
				t.Fatal(err)
			}
		}
		if ok, err := store.Exists(ctx, mediaTestKey); ok || err != nil {
			t.Fatal("deleted key still present", err)
		}
		if ok, err := store.Exists(ctx, second); !ok || err != nil {
			t.Fatal("sibling removed", err)
		}
	})

	if _, err := store.client.PutBucketLifecycleConfiguration(t.Context(), &s3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(bucket),
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{
			{
				ID:         aws.String("aster-expire-pending-uploads"),
				Status:     types.ExpirationStatusEnabled,
				Expiration: &types.LifecycleExpiration{Days: aws.Int32(1)},
				Filter:     &types.LifecycleRuleFilter{Tag: &types.Tag{Key: aws.String(pendingUploadTagKey), Value: aws.String(pendingUploadTagValue)}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	first, last := strings.Repeat("bytes", 1<<20), "last part"
	payload := first + last
	mpu, err := store.Create(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := store.ListUploads(ctx, key); err != nil || len(ids) != 1 || ids[0] != mpu {
		t.Fatalf("create reconciliation = %v, %v", ids, err)
	}
	upload, err := store.PresignPart(ctx, key, mpu, testPart(1, first), UploadTTL)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label  string
		signed filestorebiz.SignedRequest
		data   string
	}{
		{"checksum", upload, strings.Repeat("x", len(first))},
		{"length", upload, first + "x"},
		{"part number", filestorebiz.SignedRequest{URL: strings.Replace(upload.URL, "partNumber=1", "partNumber=2", 1), Headers: upload.Headers}, first},
	} {
		if code, _, _ := minioRequest(t, http.MethodPut, tc.signed, tc.data); code != http.StatusBadRequest && code != http.StatusForbidden {
			t.Fatalf("tampered %s returned %d", tc.label, code)
		}
	}
	code, headers, result := minioRequest(t, http.MethodPut, upload, first)
	if code != http.StatusOK {
		t.Fatalf("part 1 returned %d, %s", code, result)
	}
	expected := testPart(1, first)
	expected.ETag = headers.Get("ETag")
	parts, err := store.ListParts(ctx, key, mpu)
	if err != nil || len(parts) != 1 || parts[0] != expected {
		t.Fatalf("resume = %+v, %v, want %+v", parts, err, expected)
	}
	addPart := func(mpu string, n int, body string) {
		t.Helper()
		request, err := store.PresignPart(ctx, key, mpu, testPart(n, body), UploadTTL)
		if err != nil {
			t.Fatal(err)
		}
		if code, _, msg := minioRequest(t, http.MethodPut, request, body); code != http.StatusOK {
			t.Fatalf("part %d returned %d, %s", n, code, msg)
		}
	}
	addPart(mpu, 2, last)
	parts, err = store.ListParts(ctx, key, mpu)
	if err != nil || len(parts) != 2 {
		t.Fatalf("list after resume: %v, %v", parts, err)
	}
	opts := store.client.Options()
	opts.HTTPClient = loseCompletionResponse{opts.HTTPClient}
	unreliable := &S3{bucket: bucket, client: s3.New(opts)}
	if err := unreliable.Complete(ctx, key, mpu, parts); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected lost completion response: %v", err)
	}
	if ok, err := store.Exists(ctx, key); !ok || err != nil {
		t.Fatalf("lost completion response recovery: exists = %v, %v", ok, err)
	}
	if code, _, _ := minioRequest(t, http.MethodPut, upload, first); code != http.StatusNotFound {
		t.Fatalf("completed part signature was reusable: %d", code)
	}
	if _, err := store.Verify(ctx, key, int64(len(payload)), digestHex(last)); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
		t.Fatalf("wrong full-file SHA-256: %v", err)
	}
	assertMinIOTags(t, store, key, pendingUploadTag)
	for range 2 {
		if _, err := store.Verify(ctx, key, int64(len(payload)), digestHex(payload)); err != nil {
			t.Fatal(err)
		}
	}
	assertMinIOTags(t, store, key, "")

	// A concurrent upload to this key must not overwrite the verified object.
	loser, err := store.Create(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	addPart(loser, 1, "replacement")
	const preview = "files/tenant/project/derived/upload/preview"
	ignoredMPU, err := store.Create(ctx, preview)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := store.Abort(cleanup, preview, ignoredMPU); err != nil {
			t.Error(err)
		}
	})
	var sources []Source
	err = store.ScanSources(ctx, func(page []Source) error {
		sources = append(sources, page...)
		return nil
	})
	if err != nil || len(sources) < 1 || len(sources) > 2 || sources[0] != (Source{Key: key}) ||
		(len(sources) == 2 && sources[1] != (Source{Key: key, MPU: loser})) {
		t.Fatalf("inventory of committed and concurrent upload = %v, %v", sources, err)
	}
	// MinIO 0d7408fc implements ListMultipartUploads only for an exact key.
	if ids, err := store.ListUploads(ctx, key); err != nil || len(ids) != 1 || ids[0] != loser {
		t.Fatalf("exact-key inventory = %v, %v", ids, err)
	}
	if len(sources) == 1 {
		t.Log("MinIO lists incomplete uploads only for the exact source key")
	}
	parts, err = store.ListParts(ctx, key, loser)
	if err != nil || len(parts) != 1 {
		t.Fatalf("list replacement: %v, %v", parts, err)
	}
	if err := store.Complete(ctx, key, loser, parts); s3ErrorCode(err) != "PreconditionFailed" {
		t.Fatalf("expected failed precondition, got %v", err)
	}
	for range 2 {
		if err := store.Abort(ctx, key, loser); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.ListParts(ctx, key, loser); !errors.Is(err, filestorebiz.ErrNotFound) {
		t.Fatalf("aborted upload: %v", err)
	}

	download, err := store.PresignDownload(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	status, headers, downloaded := minioRequest(t, http.MethodGet, download, "")
	if status != http.StatusOK || downloaded != payload || headers.Get("Content-Disposition") != "attachment" ||
		headers.Get("Content-Type") != "application/octet-stream" || headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("MinIO GET = %d, headers %v, size %d", status, headers, len(downloaded))
	}
	// Exercise the real server's clock instead of replacing it with a mock.
	time.Sleep(time.Until(download.ExpiresAt.Add(2 * time.Second)))
	if code, _, _ := minioRequest(t, http.MethodGet, download, ""); code != http.StatusForbidden {
		t.Fatalf("expired MinIO GET = %d", code)
	}
	if err := store.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Exists(ctx, key); ok || err != nil {
		t.Fatalf("deleted object: exists = %v, %v", ok, err)
	}
}

func assertMinIOTags(t *testing.T, store *S3, key, want string) {
	t.Helper()
	tags, err := store.client.GetObjectTagging(t.Context(), &s3.GetObjectTaggingInput{Bucket: aws.String(store.bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatal(err)
	}
	if want == "" && len(tags.TagSet) == 0 {
		return
	}
	if want != "" && len(tags.TagSet) == 1 {
		tag := tags.TagSet[0]
		if aws.ToString(tag.Key)+"="+aws.ToString(tag.Value) == want {
			return
		}
	}
	t.Fatalf("unexpected MinIO tags for %s: %+v, want %q", key, tags.TagSet, want)
}

func minioRequest(t *testing.T, method string, signed filestorebiz.SignedRequest, body string) (int, http.Header, string) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), method, signed.URL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range signed.Headers {
		if k != "Content-Length" {
			req.Header.Set(k, v)
		}
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, string(payload)
}
