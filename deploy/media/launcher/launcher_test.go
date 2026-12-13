package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const id = "00112233445566778899aabbccddeeff"
const sha = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func TestOnlyPinnedRecipesAndBoundedResources(t *testing.T) {
	json := `{"CoordinatorDNS":"worker","Recipes":{"video-v1":"` + sha + `"}`
	c, err := readConfig(strings.NewReader(json + "}"))
	if err != nil || c.CPUs != 2 || c.MemoryMiB != 2048 || c.OutputMiB != 2200 || c.InputMiB != 20480 || c.timeout() != 30*time.Minute {
		t.Fatal(c, err)
	}
	for _, bad := range []string{
		json + `,"TimeoutSeconds":0}`, json + `,"Runsc":false}`, json + `,"MemoryMiB":-1}`, json + `,"OutputMiB":0}`,
		json + `,"CPUs":0}`, json + `,"InputMiB":0}`, json + `,"Command":"command"}`,
		strings.Replace(json, sha, "latest", 1) + "}", strings.Replace(json, "video-v1", "../video", 1) + "}", json + "}{}",
	} {
		if _, err := readConfig(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestControlPlane(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease := time.Now().Add(time.Second)
	a := &attempt{status: status{Attempt: id, Recipe: "image-v1", State: "running"}, sha: sha, ctx: ctx, cancel: cancel, lease: lease}
	l := launcher{cfg: config{InputMiB: 1, Recipes: map[string]string{"image-v1": sha, "image-v2": sha}}, active: a, recent: make(map[string]receipt)}
	url := "/v1/attempts/" + id + "/image-v1"
	request := func(method, path, hash string, until time.Time, size int64, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("X-Input-SHA256", hash)
		r.Header.Set("X-Lease-Until", until.Format(time.RFC3339Nano))
		r.ContentLength = size
		w := httptest.NewRecorder()
		l.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, want)
		}
	}
	request("POST", url, sha, lease, 1, 405)
	request("PUT", url+"?command=foo", sha, lease, 1, 400)
	request("PUT", url+"-unknown", sha, lease, 1, 404)
	request("PUT", url, sha, lease, 2<<20, 413)
	request("PUT", url, sha, lease.Add(time.Hour), 0, 400)
	request("PUT", url, sha, lease.Add(-time.Hour), 0, 400)
	request("PUT", url, strings.Repeat("b", 64), lease, 0, 409)
	delayed := strings.Replace(url, id, strings.Repeat("f", 32), 1)
	request("DELETE", delayed, sha, lease, 0, 200)
	request("PUT", delayed, sha, lease, 1, 409)
	request("PUT", strings.Replace(url, "image-v1", "image-v2", 1), sha, lease, 0, 409)
	request("PUT", strings.Replace(url, id, strings.Repeat("b", 32), 1), sha, lease, 1, 429)
	request("GET", url+"?file=preview", sha, lease, 0, 404)
	request("GET", url+"?file=../etc/passwd", sha, lease, 0, 400)
	request("PUT", url, sha, lease.Add(30*time.Second), 0, 200)
	request("PUT", url, sha, lease, 0, 200)
	if !a.lease.Equal(lease.Add(30 * time.Second)) {
		t.Fatal("lease regressed")
	}
	request("DELETE", url, sha, lease, 0, 200)
	if ctx.Err() == nil || a.State != "canceled" {
		t.Fatal("not canceled")
	}
	request("PUT", url, sha, lease, 0, 409)
}

func TestLeaseFencePreventsLateReady(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := &attempt{status: status{Attempt: id, Recipe: "video", State: "ready", Files: []string{"preview.mp4"}}, ctx: ctx, cancel: cancel, lease: time.Now().Add(-time.Second)}
	l := launcher{cfg: config{Recipes: map[string]string{"video": sha}}, active: a}
	w := httptest.NewRecorder()
	l.ServeHTTP(w, httptest.NewRequest("GET", "/v1/attempts/"+id+"/video?file=preview.mp4", nil))
	if w.Code != 404 || ctx.Err() == nil || a.Files != nil {
		t.Fatal("expired output visible")
	}
}
