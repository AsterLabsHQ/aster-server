package filestore

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

const (
	mediaTestID      = "01969012-488a-7764-9770-b91581a638b3"
	mediaTestRoot    = "files/tenant/project/derived/" + mediaTestID + "/"
	mediaTestAttempt = mediaTestRoot + "preview-v1/1/00000000000000000000000000000001/"
	mediaTestKey     = mediaTestAttempt + "thumb.png"
)

func TestMediaBoundary(t *testing.T) {
	store := testS3(t, "http://private.example.test", "https://public.example.test")
	ctx := t.Context()
	for _, prefix := range []string{"", "files/", "files/tenant/project/derived/", "files/tenant/project/source/" + mediaTestID + "/", strings.TrimSuffix(mediaTestRoot, "/"), mediaTestRoot + "preview-v1/1/", mediaTestAttempt + "../", mediaTestKey, strings.TrimSuffix(mediaTestAttempt, "/"), strings.Replace(mediaTestAttempt, "/1/", "/0/", 1)} {
		if err := store.DeleteDerived(ctx, prefix); !errors.Is(err, errMediaKey) {
			t.Fatalf("unsafe deletion prefix %q: %v", prefix, err)
		}
	}
	if _, err := store.OpenSource(ctx, mediaTestKey); !errors.Is(err, errMediaKey) {
		t.Fatal("opened derivative as original")
	}
	if err := store.PutDerived(ctx, "files/tenant/project/source/"+mediaTestID, strings.NewReader("a"), 1, digestHex("a")); !errors.Is(err, errMediaKey) {
		t.Fatal("overwrote source")
	}
	for _, tc := range [][2]int64{{-1, 1}, {0, 0}, {1, math.MaxInt64}} {
		if _, err := store.OpenDerived(ctx, mediaTestKey, tc[0], tc[1]); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
			t.Fatal("invalid frame range accepted")
		}
	}
	const xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	for file, mime := range map[string]string{
		"thumb.png": "image/png", "proxy.mp4": "video/mp4", "audio.m4a": "audio/mp4",
		"work-items-20261224-0230.csv": "text/csv; charset=utf-8", "work-items-20261224-0230.xlsx": xlsx,
	} {
		disposition := "inline"
		if strings.HasPrefix(file, "work-items-") {
			disposition = `attachment; filename="` + file + `"`
		}
		get, err := store.SignDerived(ctx, mediaTestAttempt+file, mime)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(get.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Host != "public.example.test" || q.Get("response-content-disposition") != disposition || q.Get("response-content-type") != mime || q.Get("response-cache-control") != "private, no-store" || q.Get("X-Amz-Expires") != "60" {
			t.Fatal("unsafe preview signature")
		}
	}
	for _, pair := range [][2]string{{"frames.bin", "video/mp4"}, {"thumb.png", "image/svg+xml"}, {"audio.m4a", "video/mp4"}, {"thumb.png", "text/html"}, {"frames.bin", ""}, {"rows.csv", "text/html"}, {"rows.csv", "text/csv"}, {"rows.html", "text/html"}} {
		if _, err := store.SignDerived(ctx, mediaTestAttempt+pair[0], pair[1]); err == nil {
			t.Fatalf("unsafe signature: %v", pair)
		}
	}
}

func TestMediaStreamingAndReplay(t *testing.T) {
	const payload = "frame"
	sum := sha256.Sum256([]byte(payload))
	digest := base64.StdEncoding.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			if r.ContentLength != 5 || r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Checksum-Sha256") == "" || !strings.Contains(r.Header.Get("Authorization"), "x-amz-checksum-sha256") {
				t.Errorf("missing conditional checksum PUT")
			}
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				return
			}
			if r.URL.Path == "/aster-files/"+mediaTestKey {
				w.WriteHeader(http.StatusPreconditionFailed)
				fmt.Fprint(w, "<Error><Code>PreconditionFailed</Code></Error>")
			}
		case "HEAD":
			if r.Header.Get("X-Amz-Checksum-Mode") != "ENABLED" {
				t.Error("replay missing checksum request")
			}
			w.Header().Set("Content-Length", "5")
			w.Header().Set("X-Amz-Checksum-Sha256", digest)
		default:
			t.Error("unexpected storage request")
		}
	}))
	defer server.Close()
	s := testS3(t, server.URL, "")
	for _, tc := range []struct {
		file, body, digest string
		ok                 bool
	}{
		{"proxy.mp4", payload, payload, true}, {"thumb.png", payload, payload, true},
		{"thumb.png", "other", "other", false}, {"cover.png", payload, "other", false},
		{"cover.png", "fram", payload, false}, {"cover.png", payload + "x", payload, false},
	} {
		err := s.PutDerived(t.Context(), mediaTestAttempt+tc.file, strings.NewReader(tc.body), 5, digestHex(tc.digest))
		if (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestMediaRangeAndDeleteVerification(t *testing.T) {
	const source = "files/tenant/project/source/" + mediaTestID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/aster-files/"+source && r.Method == "GET":
			if r.Header.Get("Range") != "" {
				t.Error("unexpected original range")
			}
			fmt.Fprint(w, "original")
		case r.Method == "DELETE":
			if r.URL.Path != "/aster-files/"+mediaTestKey {
				t.Errorf("unexpected key %q", r.URL.Path)
			}
			w.WriteHeader(204)
		case r.URL.Query().Get("list-type") == "2":
			key := mediaTestKey
			if r.URL.Query().Get("prefix") != mediaTestRoot {
				key = "files/tenant/project/source/" + mediaTestID
			}
			fmt.Fprintf(w, "<ListBucketResult><Contents><Key>%s</Key></Contents></ListBucketResult>", key)
		default:
			if r.Header.Get("Range") != "bytes=2-4" {
				t.Error("missing frame range")
			}
			if strings.HasSuffix(r.URL.Path, "frames.bin") {
				w.Header().Set("Content-Range", "bytes 2-4/10")
				w.WriteHeader(206)
			}
			fmt.Fprint(w, "abc")
		}
	}))
	defer server.Close()
	s := testS3(t, server.URL, "")
	ctx := t.Context()
	original, err := s.OpenSource(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(original)
	original.Close()
	if err != nil || string(raw) != "original" {
		t.Fatal("unexpected source data")
	}
	r, err := s.OpenDerived(ctx, mediaTestAttempt+"frames.bin", 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(data) != "abc" {
		t.Fatal("unexpected frame data")
	}
	if _, err := s.OpenDerived(ctx, mediaTestKey, 2, 3); !errors.Is(err, filestorebiz.ErrIntegrityMismatch) {
		t.Fatal("ignored Range")
	}
	if err := s.DeleteDerived(ctx, mediaTestAttempt); !errors.Is(err, errMediaKey) {
		t.Fatal("accepted out-of-prefix list result")
	}
	if err := s.DeleteDerived(ctx, mediaTestRoot); err == nil {
		t.Fatal("refund before confirmed deletion")
	}
}
