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
)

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
	const key, legacyKey, payload = "tenant/project/upload", "tenant/project/legacy", "real object payload"
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, key := range []string{key, legacyKey} {
			if err := store.Delete(cleanup, key); err != nil {
				t.Error(err)
			}
		}
		if _, err := store.client.DeleteBucket(cleanup, &s3.DeleteBucketInput{Bucket: aws.String(bucket)}); err != nil {
			t.Error(err)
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

	object := objectFor("text/plain", payload)
	upload, err := store.PresignUpload(t.Context(), key, object)
	if err != nil {
		t.Fatal(err)
	}
	withoutTag := upload
	withoutTag.Headers = make(map[string]string, len(upload.Headers))
	for name, value := range upload.Headers {
		if name != "X-Amz-Tagging" {
			withoutTag.Headers[name] = value
		}
	}
	if code, _, _ := minioRequest(t, http.MethodPut, withoutTag, payload); code != http.StatusBadRequest && code != http.StatusForbidden {
		t.Fatalf("MinIO accepted an upload with the signed lifecycle tag omitted, status %d", code)
	}
	if code, _, _ := minioRequest(t, http.MethodPut, upload, strings.Repeat("x", len(payload))); code != http.StatusBadRequest {
		t.Fatalf("MinIO accepted a forged checksum, status %d", code)
	}
	if code, _, _ := minioRequest(t, http.MethodPut, upload, payload); code != http.StatusOK {
		t.Fatalf("MinIO PUT = %d", code)
	}
	if code, _, _ := minioRequest(t, http.MethodPut, upload, payload); code != http.StatusPreconditionFailed {
		t.Fatalf("MinIO replay PUT = %d", code)
	}
	stored, err := store.Stat(t.Context(), key)
	if err != nil || stored != object {
		t.Fatalf("MinIO HEAD = %+v, %v; want %+v", stored, err, object)
	}
	assertMinIOTags(t, store, key, pendingUploadTag)
	for range 2 {
		if err := store.RetainUpload(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	}
	assertMinIOTags(t, store, key, "")
	for range 2 {
		if err := store.Import(t.Context(), legacyKey, object, io.LimitReader(strings.NewReader(payload), int64(len(payload)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Import(t.Context(), legacyKey, objectFor("text/plain", "other bytes"), strings.NewReader("other bytes")); !errors.Is(err, ErrIntegrityMismatch) {
		t.Fatalf("MinIO accepted a different payload for an immutable migration key: %v", err)
	}

	assertMinIOTags(t, store, legacyKey, "")

	download, err := store.PresignDownload(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	status, headers, downloaded := minioRequest(t, http.MethodGet, download, "")
	if status != http.StatusOK || downloaded != payload || headers.Get("Content-Disposition") != "attachment" ||
		headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("MinIO GET = %d, headers %v, body %q", status, headers, downloaded)
	}
	// Exercise the real server's clock instead of replacing it with a mock.
	time.Sleep(time.Until(download.ExpiresAt.Add(2 * time.Second)))
	if code, _, _ := minioRequest(t, http.MethodGet, download, ""); code != http.StatusForbidden {
		t.Fatalf("expired MinIO GET = %d", code)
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

func minioRequest(t *testing.T, method string, signed SignedRequest, body string) (int, http.Header, string) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(signedRequestForTest(t, method, signed, body))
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
