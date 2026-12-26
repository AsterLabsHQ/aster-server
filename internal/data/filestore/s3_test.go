package filestore

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

func digestHex(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func testPart(number int, body string) filestorebiz.Part {
	return filestorebiz.Part{Number: number, SizeBytes: int64(len(body)), SHA256: digestHex(body)}
}

func testS3(t *testing.T, endpoint, public string) *S3 {
	t.Helper()
	store, err := NewS3(t.Context(), S3Config{
		Region: "us-east-1", Bucket: "aster-files", PathStyle: true,
		Endpoint: endpoint, PublicEndpoint: public,
		AccessKeyID: "test-identity", SecretAccessKey: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestS3PresignedMultipartAndDownload(t *testing.T) {
	store := testS3(t, "http://private-store.example.test:9000", "https://object-store.example.test")
	const key, mpu = "tenant/project/object", "upload+id/=1"
	part := testPart(7, "body")
	put, err := store.PresignPart(t.Context(), key, mpu, part, 29*time.Second+time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(put.URL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Host != "object-store.example.test" || parsed.Path != "/aster-files/"+key ||
		query.Get("uploadId") != mpu || query.Get("partNumber") != "7" || query.Get("X-Amz-Expires") != "29" {
		t.Fatal("missing multipart binding, lifetime, or public endpoint")
	}
	if got := query.Get("X-Amz-SignedHeaders"); got != "content-length;host;x-amz-checksum-sha256" {
		t.Fatalf("unexpected signed headers: %q", got)
	}
	digest := sha256.Sum256([]byte("body"))
	if put.Headers["Content-Length"] != "4" || put.Headers["X-Amz-Checksum-Sha256"] != base64.StdEncoding.EncodeToString(digest[:]) {
		t.Fatalf("unexpected part headers: %v", put.Headers)
	}
	for _, ttl := range []time.Duration{-1, 0, time.Millisecond, UploadTTL + 1} {
		if _, err := store.PresignPart(t.Context(), key, mpu, part, ttl); err == nil {
			t.Fatalf("accepted invalid TTL %s", ttl)
		}
	}
	for _, p := range []filestorebiz.Part{{}, testPart(0, "a"), testPart(10001, "a"), testPart(1, ""), {Number: 2, SizeBytes: 3, SHA256: strings.Repeat("z", 64)}} {
		if _, err := store.PresignPart(t.Context(), key, mpu, p, UploadTTL); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
			t.Fatalf("expected invalid part rejection, got %v", err)
		}
	}
	if _, err := store.PresignPart(t.Context(), "files/../a", mpu, part, UploadTTL); err == nil {
		t.Fatal("accepted invalid key")
	}
	get, err := store.PresignDownload(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err = url.Parse(get.URL)
	if err != nil {
		t.Fatal(err)
	}
	query = parsed.Query()
	signTime, err := time.Parse("20060102T150405Z", query.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	if query.Get("X-Amz-Expires") != "60" || !get.ExpiresAt.Equal(signTime.Add(time.Minute)) ||
		query.Get("response-content-disposition") != "attachment" ||
		query.Get("response-content-type") != "application/octet-stream" ||
		query.Get("response-cache-control") != "private, no-store" {
		t.Fatal("download signature lacks expected lifetime or headers")
	}
	preview, err := store.PresignPreview(t.Context(), key, "image/png")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err = url.Parse(preview.URL)
	if err != nil {
		t.Fatal(err)
	}
	query = parsed.Query()
	if query.Get("X-Amz-Expires") != "60" || query.Get("response-content-disposition") != "inline" ||
		query.Get("response-content-type") != "image/png" || query.Get("response-cache-control") != "private, no-store" {
		t.Fatal("preview signature lacks expected lifetime or headers")
	}
	if _, err := store.PresignPreview(t.Context(), "files/../a", "image/png"); err == nil {
		t.Fatal("accepted invalid key")
	}
}

func TestS3VerifyUsesBytesAndRetainsOnlyValidObject(t *testing.T) {
	const body = "body"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/aster-files/missing":
			w.WriteHeader(http.StatusNotFound)
			return
		case "/aster-files/denied":
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodDelete {
			if r.URL.Path != "/aster-files/valid" || !r.URL.Query().Has("tagging") {
				t.Errorf("unexpected tag removal: %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("X-Amz-Meta-Sha256", digestHex(body))
		w.Header().Set("X-Amz-Checksum-Type", "COMPOSITE")
		w.(http.Flusher).Flush() // no Content-Length, bound the stream during verification
		if r.URL.Path == "/aster-files/forged" {
			io.WriteString(w, "fake")
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	store := testS3(t, server.URL, "")
	ctx := t.Context()
	for _, known := range []string{digestHex(body), ""} {
		if digest, err := store.Verify(ctx, "valid", 4, known); err != nil || digest != digestHex(body) {
			t.Fatalf("digest %q: %v", digest, err)
		}
	}
	for _, tc := range []struct {
		key  string
		size int64
	}{{"forged", 4}, {"short", 5}, {"long", 3}} {
		if _, err := store.Verify(ctx, tc.key, tc.size, digestHex(body)); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
			t.Fatalf("expected integrity error for %s: %v", tc.key, err)
		}
	}
	if ok, err := store.Exists(ctx, "missing"); ok || err != nil {
		t.Fatalf("missing = %v, %v", ok, err)
	}
	if ok, err := store.Exists(ctx, "denied"); ok || err == nil || errors.Is(err, filestorebiz.ErrNotFound) {
		t.Fatalf("denied = %v, %v", ok, err)
	}
}

func TestS3ReconciliationPagesAndConditionalCompletion(t *testing.T) {
	digest := sha256.Sum256([]byte("part"))
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Has("uploads"):
			if q.Get("prefix") != "blob" {
				t.Errorf("unexpected prefix %q", q.Get("prefix"))
			}
			if q.Get("key-marker") == "" {
				io.WriteString(w, "<ListMultipartUploadsResult><IsTruncated>true</IsTruncated><NextKeyMarker>blob</NextKeyMarker><NextUploadIdMarker>a</NextUploadIdMarker><Upload><Key>blob</Key><UploadId>a</UploadId></Upload></ListMultipartUploadsResult>")
				return
			}
			if q.Get("upload-id-marker") != "a" {
				t.Error("lost upload ID marker")
			}
			io.WriteString(w, "<ListMultipartUploadsResult><IsTruncated>false</IsTruncated><Upload><Key>blob</Key><UploadId>b</UploadId></Upload><Upload><Key>blob-other</Key><UploadId>c</UploadId></Upload></ListMultipartUploadsResult>")
		case r.Method == http.MethodPost:
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), checksum) || r.Header.Get("If-None-Match") != "*" {
				t.Errorf("completion lost conditional or checksum: %v", err)
			}
			io.WriteString(w, "<CompleteMultipartUploadResult></CompleteMultipartUploadResult>")
		default:
			n := 1
			if q.Get("part-number-marker") == "1" {
				n = 2
			}
			fmt.Fprintf(w, "<ListPartsResult><IsTruncated>%t</IsTruncated><NextPartNumberMarker>%d</NextPartNumberMarker><Part><PartNumber>%d</PartNumber><Size>4</Size><ETag>etag%d</ETag><ChecksumSHA256>%s</ChecksumSHA256></Part></ListPartsResult>", n == 1, n, n, n, checksum)
		}
	}))
	t.Cleanup(server.Close)
	store := testS3(t, server.URL, "")
	ctx := t.Context()
	uploads, err := store.ListUploads(ctx, "blob")
	if err != nil || !reflect.DeepEqual(uploads, []string{"a", "b"}) {
		t.Fatalf("exact-key reconciliation = %v, %v", uploads, err)
	}
	parts, err := store.ListParts(ctx, "blob", "a")
	if err != nil || len(parts) != 2 {
		t.Fatalf("list parts = %v, %v", parts, err)
	}
	for i, p := range parts {
		want := testPart(i+1, "part")
		want.ETag = "etag" + strconv.Itoa(i+1)
		if p != want {
			t.Fatalf("part %d = %v, want %v", i, p, want)
		}
	}
	if err := store.Complete(ctx, "blob", "a", parts[1:]); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
		t.Fatalf("unexpected gap result: %v", err)
	}
	if err := store.Complete(ctx, "blob", "a", parts); err != nil {
		t.Fatal(err)
	}
}

func TestS3ScanSourcesFiltersAndPaginates(t *testing.T) {
	const key = "files/t/p/source/first"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || q.Get("prefix") != "files/" {
			t.Errorf("expected read-only inventory of files/, got %s %q", r.Method, q.Get("prefix"))
		}
		switch {
		case q.Get("list-type") == "2" && !q.Has("continuation-token"):
			io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken>
				<Contents><Key>files/t/p/derived/first</Key></Contents>
				<Contents><Key>files/t/p/source/first</Key></Contents>
				<Contents><Key>files/t/p/source/first/extra</Key></Contents>
				<Contents><Key>files/t/../source/path</Key></Contents>
				<Contents><Key>old/t/p/source/first</Key></Contents></ListBucketResult>`)
		case q.Get("continuation-token") == "next":
			io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated>
				<Contents><Key>files/t/p/source/second</Key></Contents></ListBucketResult>`)
		case q.Has("uploads") && !q.Has("key-marker"):
			fmt.Fprintf(w, `<ListMultipartUploadsResult><IsTruncated>true</IsTruncated>
				<NextKeyMarker>%s</NextKeyMarker><NextUploadIdMarker>m1</NextUploadIdMarker>
				<Upload><Key>%s</Key><UploadId>m1</UploadId></Upload>
				<Upload><Key>files/t/p/derived/preview</Key><UploadId>unrelated</UploadId></Upload></ListMultipartUploadsResult>`, key, key)
		case q.Get("key-marker") == key && q.Get("upload-id-marker") == "m1":
			fmt.Fprintf(w, `<ListMultipartUploadsResult><IsTruncated>false</IsTruncated>
				<Upload><Key>%s</Key><UploadId>m2</UploadId></Upload></ListMultipartUploadsResult>`, key)
		default:
			t.Errorf("unexpected page query: %v", q)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	store := testS3(t, server.URL, "")
	var pages [][]Source
	err := store.ScanSources(t.Context(), func(page []Source) error {
		pages = append(pages, page)
		return nil
	})
	want := [][]Source{{{Key: key}}, {{Key: "files/t/p/source/second"}}, {{Key: key, MPU: "m1"}}, {{Key: key, MPU: "m2"}}}
	if err != nil || !reflect.DeepEqual(pages, want) {
		t.Fatalf("scan = %v, %v, want %v", pages, err, want)
	}
	stop := errors.New("stop visit")
	if err := store.ScanSources(t.Context(), func([]Source) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("visitor failure: %v", err)
	}
}

func TestS3ScanSourcesRejectsRepeatedCursors(t *testing.T) {
	for _, stage := range []string{"object", "multipart"} {
		t.Run(stage, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Query().Has("uploads"):
					io.WriteString(w, `<ListMultipartUploadsResult><IsTruncated>true</IsTruncated>
						<NextKeyMarker>files/t/p/source/same</NextKeyMarker><NextUploadIdMarker>x</NextUploadIdMarker></ListMultipartUploadsResult>`)
				case stage == "object":
					io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>`)
				default:
					io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
				}
			}))
			t.Cleanup(server.Close)
			err := testS3(t, server.URL, "").ScanSources(t.Context(), func([]Source) error { return nil })
			if err == nil || !strings.Contains(err.Error(), "non-advancing S3 "+stage) {
				t.Fatalf("expected stalled cursor error, got %v", err)
			}
		})
	}
}
