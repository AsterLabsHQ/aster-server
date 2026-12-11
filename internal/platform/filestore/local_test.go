package filestore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func objectFor(contentType, payload string) Object {
	return Object{
		SizeBytes: int64(len(payload)), ContentType: contentType,
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(payload))),
	}
}

func newTestLocal(t *testing.T) (*Local, *atomic.Int64) {
	t.Helper()
	var clock atomic.Int64
	clock.Store(time.Date(2026, time.December, 11, 3, 0, 0, 0, time.UTC).Unix())
	local, err := NewLocal(LocalConfig{
		Directory: t.TempDir(), BaseURL: "https://assets.example.test/internal/filestore/",
		SigningKey: bytes.Repeat([]byte{0x37}, 32),
		Now:        func() time.Time { return time.Unix(clock.Load(), 0) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	return local, &clock
}

func signedRequestForTest(t *testing.T, method string, signed SignedRequest, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, signed.URL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range signed.Headers {
		if name != "Content-Length" {
			request.Header.Set(name, value)
		}
	}
	return request
}

func serveLocal(t *testing.T, store *Local, method string, signed SignedRequest, body string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	store.ServeHTTP(response, signedRequestForTest(t, method, signed, body))
	return response
}

func requireStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("HTTP status = %d, want %d, body = %q", response.Code, want, response.Body.String())
	}
}

func TestLocalSignedUploadDownloadExpiryAndIntegrity(t *testing.T) {
	store, clock := newTestLocal(t)
	const key = "tenant/project/object"
	const payload = "<script>alert(1)</script>"
	object := objectFor("text/html", payload)
	upload, err := store.PresignUpload(t.Context(), key, object)
	if err != nil {
		t.Fatal(err)
	}
	if upload.ExpiresAt.Unix() != clock.Load()+int64(UploadTTL/time.Second) {
		t.Fatalf("unexpected upload expiry: %s", upload.ExpiresAt)
	}
	requireStatus(t, serveLocal(t, store, http.MethodPut, upload, payload+" "), http.StatusBadRequest)
	requireStatus(t, serveLocal(t, store, http.MethodPut, upload, strings.Repeat("x", len(payload))), http.StatusBadRequest)
	if _, err := store.Stat(t.Context(), key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid signed uploads published an object: %v", err)
	}
	requireStatus(t, serveLocal(t, store, http.MethodPut, upload, payload), http.StatusOK)
	requireStatus(t, serveLocal(t, store, http.MethodPut, upload, payload), http.StatusPreconditionFailed)
	got, err := store.Stat(t.Context(), key)
	if err != nil || got != object {
		t.Fatalf("stat = %+v, %v, want %+v", got, err, object)
	}

	download, err := store.PresignDownload(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if download.ExpiresAt.Unix() != clock.Load()+int64(DownloadTTL/time.Second) {
		t.Fatalf("unexpected download expiry: %s", download.ExpiresAt)
	}
	requireStatus(t, serveLocal(t, store, http.MethodHead, download, ""), http.StatusForbidden)
	response := serveLocal(t, store, http.MethodGet, download, "")
	requireStatus(t, response, http.StatusOK)
	if response.Body.String() != payload || response.Header().Get("Content-Type") != "text/html" ||
		response.Header().Get("X-Content-Type-Options") != "nosniff" ||
		response.Header().Get("Content-Disposition") != "attachment" ||
		response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unsafe signed download: headers %v, body %q", response.Header(), response.Body)
	}

	rangeRequest := signedRequestForTest(t, http.MethodGet, download, "")
	rangeRequest.Header.Set("Range", "bytes=1-3")
	partial := httptest.NewRecorder()
	store.ServeHTTP(partial, rangeRequest)
	requireStatus(t, partial, http.StatusPartialContent)
	if partial.Body.String() != payload[1:4] {
		t.Fatalf("unexpected ranged payload: %q", partial.Body)
	}
	clock.Store(download.ExpiresAt.Unix())
	requireStatus(t, serveLocal(t, store, http.MethodGet, download, ""), http.StatusForbidden)

	if err := store.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat(t.Context(), key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted object stat returned %v", err)
	}
}

func TestLocalRejectsInvalidKeysModifiedSignaturesAndHeaders(t *testing.T) {
	store, _ := newTestLocal(t)
	const key, payload = "tenant/one", "test"
	object := objectFor("text/plain", payload)
	for _, key := range []string{"", "../outside", "/absolute", "tenant//name", "tenant/a\\b", "tenant/a%2Fb"} {
		if _, err := store.PresignUpload(t.Context(), key, object); err == nil {
			t.Fatalf("accepted invalid object key %q", key)
		}
	}
	signed, err := store.PresignUpload(t.Context(), key, object)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	tampered := signed
	endpoint.Path = strings.Replace(endpoint.Path, "/one", "/two", 1)
	tampered.URL = endpoint.String()
	requireStatus(t, serveLocal(t, store, http.MethodPut, tampered, payload), http.StatusForbidden)
	tampered.URL = signed.URL + "&signature=00"
	requireStatus(t, serveLocal(t, store, http.MethodPut, tampered, payload), http.StatusForbidden)

	for _, name := range []string{"Content-Type", "If-None-Match", "X-Amz-Checksum-Sha256"} {
		request := signedRequestForTest(t, http.MethodPut, signed, payload)
		request.Header.Set(name, "tampered")
		response := httptest.NewRecorder()
		store.ServeHTTP(response, request)
		requireStatus(t, response, http.StatusBadRequest)
	}
}

func TestLocalConcurrentPublicationIsImmutable(t *testing.T) {
	store, _ := newTestLocal(t)
	const key = "tenant/concurrent"
	const racers = 8
	outcomes := make(chan int, racers)
	payloads := make([]string, racers)
	requests := make([]*http.Request, racers)
	for i := range payloads {
		payloads[i] = fmt.Sprintf("payload-%d", i)
		upload, err := store.PresignUpload(t.Context(), key, objectFor("text/plain", payloads[i]))
		if err != nil {
			t.Fatal(err)
		}
		requests[i] = signedRequestForTest(t, http.MethodPut, upload, payloads[i])
	}
	var users sync.WaitGroup
	start := make(chan struct{})
	for _, request := range requests {
		users.Go(func() {
			<-start
			response := httptest.NewRecorder()
			store.ServeHTTP(response, request)
			outcomes <- response.Code
		})
	}
	close(start)
	users.Wait()
	close(outcomes)
	var successful int
	for code := range outcomes {
		switch code {
		case http.StatusOK:
			successful++
		case http.StatusPreconditionFailed:
		default:
			t.Fatalf("unexpected upload status: %d", code)
		}
	}
	if successful != 1 {
		t.Fatalf("published %d uploads, want one", successful)
	}
	stat, err := store.Stat(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range payloads {
		if stat == objectFor("text/plain", payload) {
			return
		}
	}
	t.Fatalf("unexpected object: %+v", stat)
}

func TestLocalRejectsPublicationAfterExpiry(t *testing.T) {
	store, clock := newTestLocal(t)
	const key, payload = "tenant/late", "test"
	upload, err := store.PresignUpload(t.Context(), key, objectFor("text/plain", payload))
	if err != nil {
		t.Fatal(err)
	}
	request := signedRequestForTest(t, http.MethodPut, upload, payload)
	request.Body = timedBody{
		Reader: strings.NewReader(payload),
		atRead: func() { clock.Store(upload.ExpiresAt.Unix()) },
	}
	response := httptest.NewRecorder()
	store.ServeHTTP(response, request)
	requireStatus(t, response, http.StatusForbidden)
	if _, err := store.Stat(t.Context(), key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired upload was published: %v", err)
	}
}

type timedBody struct {
	*strings.Reader
	atRead func()
}

func (body timedBody) Read(buffer []byte) (int, error) {
	body.atRead()
	return body.Reader.Read(buffer)
}

func (timedBody) Close() error { return nil }

func TestLocalImportRejectsLengthMismatchAndIsIdempotent(t *testing.T) {
	store, _ := newTestLocal(t)
	const key, payload = "tenant/import", "test"
	object := objectFor("text/plain", payload)
	for _, body := range []string{"t", payload + "!", "fake"} {
		if err := store.Import(t.Context(), key, object, strings.NewReader(body)); !errors.Is(err, ErrIntegrityMismatch) {
			t.Fatalf("Import %q returned %v", body, err)
		}
	}
	for range 2 {
		if err := store.Import(t.Context(), key, object, strings.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Import(t.Context(), key, objectFor("text/plain", "fake"), strings.NewReader("fake")); !errors.Is(err, ErrIntegrityMismatch) {
		t.Fatalf("attempt to replace existing object returned %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := store.Import(ctx, "tenant/canceled", object, strings.NewReader(payload)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled import returned %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(store.root.Name(), localStagingDirectory))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary data escaped cleanup: %v", entries)
	}
}

func TestLocalDownloadCanFinishAfterLinkExpiry(t *testing.T) {
	store, clock := newTestLocal(t)
	const key = "tenant/in-flight-download"
	payload := strings.Repeat("content", 20*1024)
	if err := store.Import(t.Context(), key, objectFor("text/plain", payload), strings.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	download, err := store.PresignDownload(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	response := &expiringResponseRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		advance:          func() { clock.Store(download.ExpiresAt.Unix()) },
	}
	store.ServeHTTP(response, signedRequestForTest(t, http.MethodGet, download, ""))
	requireStatus(t, response.ResponseRecorder, http.StatusOK)
	if response.writes < 2 || response.Body.String() != payload {
		t.Fatalf("in-flight download stopped on expiration: %d writes, %d bytes", response.writes, response.Body.Len())
	}
	requireStatus(t, serveLocal(t, store, http.MethodGet, download, ""), http.StatusForbidden)
}

type expiringResponseRecorder struct {
	*httptest.ResponseRecorder
	advance func()
	writes  int
}

func (response *expiringResponseRecorder) Write(data []byte) (int, error) {
	response.writes++
	response.advance()
	return response.ResponseRecorder.Write(data)
}

func TestLocalDeleteReclaimsOnlyExpiredStagesForItsKey(t *testing.T) {
	store, clock := newTestLocal(t)
	now := time.Unix(clock.Load(), 0)
	const key = "tenant/interrupted"
	expired := localStageName(key, now)
	active := localStageName(key, now.Add(UploadTTL))
	neighbor := localStageName("tenant/other-object", now.Add(-time.Second))
	migrating := localStageName(key, time.Time{})
	for _, name := range []string{expired, active, neighbor, migrating} {
		if err := store.root.WriteFile(name, []byte("incomplete payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	restarted, err := NewLocal(LocalConfig{
		Directory: store.root.Name(), BaseURL: store.baseURL.String(),
		SigningKey: store.signingKey, Now: store.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	if err := restarted.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.root.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted HTTP upload was not reclaimed: %v", err)
	}
	for _, protected := range []string{active, neighbor, migrating} {
		if _, err := restarted.root.Stat(protected); err != nil {
			t.Fatalf("cleanup deleted another stage %s: %v", protected, err)
		}
	}
	clock.Store(now.Add(UploadTTL).Unix())
	if err := restarted.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.root.Stat(active); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later HTTP stage was not reclaimed after expiry: %v", err)
	}
}
