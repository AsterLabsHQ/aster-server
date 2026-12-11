package filestore

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestS3SignsActualIntegrityAndConditionalWriteHeaders(t *testing.T) {
	store, err := NewS3(t.Context(), S3Config{
		Region: "us-east-1", Bucket: "aster-files", PathStyle: true,
		Endpoint: "http://private-store.example.test:9000", PublicEndpoint: "https://object-store.example.test",
		AccessKeyID: "test-identity", SecretAccessKey: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	const key = "tenant/project/object"
	object := objectFor("text/plain", "body")
	put, err := store.PresignUpload(t.Context(), key, object)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(put.URL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "object-store.example.test" || parsed.Path != "/aster-files/"+key {
		t.Fatalf("unexpected public S3 URL: %q", parsed.Redacted())
	}
	if got := parsed.Query().Get("X-Amz-SignedHeaders"); got != "content-length;content-type;host;if-none-match;x-amz-checksum-sha256;x-amz-tagging" {
		t.Fatalf("unexpected signed headers: %q", got)
	}
	if put.Headers["Content-Length"] != "4" || put.Headers["If-None-Match"] != "*" ||
		put.Headers["X-Amz-Checksum-Sha256"] == "" || put.Headers["X-Amz-Tagging"] != "aster-upload=pending" {
		t.Fatalf("unexpected S3 upload headers: %v", put.Headers)
	}

	get, err := store.PresignDownload(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err = url.Parse(get.URL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	signTime, err := time.Parse("20060102T150405Z", query.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	if query.Get("X-Amz-Expires") != "60" || !get.ExpiresAt.Equal(signTime.Add(time.Minute)) ||
		query.Get("response-content-disposition") != "attachment" ||
		query.Get("response-cache-control") != "private, no-store" {
		t.Fatalf("download signature lacks configured lifetime/attachment headers")
	}
}

func TestS3StatRejectsUserMetadataAndCompositeChecksums(t *testing.T) {
	object := objectFor("text/plain", "body")
	digest, err := hex.DecodeString(object.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodHead || request.Header.Get("X-Amz-Checksum-Mode") != "ENABLED" {
			t.Errorf("expected a checksum-enabling HEAD request, got %s, checksum mode %q", request.Method, request.Header.Get("X-Amz-Checksum-Mode"))
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Length", strconv.FormatInt(object.SizeBytes, 10))
		writer.Header().Set("Content-Type", object.ContentType)
		writer.Header().Set("X-Amz-Meta-Sha256", object.SHA256)
		switch request.URL.Path {
		case "/aster-files/missing":
			writer.WriteHeader(http.StatusNotFound)
			return
		case "/aster-files/denied":
			writer.WriteHeader(http.StatusForbidden)
			return
		case "/aster-files/verified":
			writer.Header().Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(digest))
		case "/aster-files/composite":
			writer.Header().Set("X-Amz-Checksum-Type", "COMPOSITE")
			writer.Header().Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(digest))
		}
		writer.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	store, err := NewS3(t.Context(), S3Config{
		Region: "us-east-1", Bucket: "aster-files", PathStyle: true, Endpoint: server.URL,
		AccessKeyID: "test-identity", SecretAccessKey: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Stat(t.Context(), "verified")
	if err != nil || got != object {
		t.Fatalf("stat = %+v, %v, want %+v", got, err, object)
	}
	for _, key := range []string{"metadata", "composite"} {
		if _, err := store.Stat(t.Context(), key); !errors.Is(err, ErrIntegrityMismatch) {
			t.Fatalf("stat for %s = %v", key, err)
		}
	}
	if _, err := store.Stat(t.Context(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing object stat = %v", err)
	}
	if _, err := store.Stat(t.Context(), "denied"); err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("denied object stat = %v", err)
	}
}
