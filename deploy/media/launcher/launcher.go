package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxLease = time.Minute

type node interface {
	Prepare(dir string) error
	Run(ctx context.Context, dir, rootfs, recipeID string) error
	Results(dir string) ([]string, error)
	Clean(dir string) error
}

type status struct {
	Attempt string   `json:"attempt"`
	Recipe  string   `json:"recipe"`
	State   string   `json:"state"`
	Files   []string `json:"files,omitempty"`
}
type attempt struct {
	status
	dir, sha  string
	ctx       context.Context
	cancel    context.CancelFunc
	lease     time.Time
	downloads sync.WaitGroup
}
type receipt struct {
	status
	until time.Time
}

// One slot per node, including staging and delivery. The launcher never publishes.
type launcher struct {
	cfg    config
	node   node
	mu     sync.Mutex
	active *attempt
	recent map[string]receipt
}

func (l *launcher) expire(a *attempt) {
	if a.ctx.Err() != nil || !time.Now().Before(a.lease) {
		a.cancel()
		if a.State != "failed" {
			a.State = "canceled"
		}
		a.Files = nil
	}
}

func (l *launcher) reap(ctx context.Context) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			l.mu.Lock()
			if a := l.active; a != nil {
				l.expire(a)
			}
			for id, r := range l.recent {
				if !now.Before(r.until) {
					delete(l.recent, id)
				}
			}
			l.mu.Unlock()
		}
	}
}

// Never release a slot while a previous sandbox, mount or reader can still exist.
func (l *launcher) finish(a *attempt) {
	a.downloads.Wait()
	for {
		if err := l.node.Clean(a.dir); err == nil {
			break
		} else {
			log.Printf("cleanup %s: %v", a.Attempt, err)
		}
		time.Sleep(time.Second)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recent[a.Attempt] = receipt{status: a.status, until: time.Now().Add(maxLease)}
	l.active = nil
}

func (l *launcher) execute(a *attempt) {
	root := filepath.Join(imageDir, l.cfg.Recipes[a.Recipe], "rootfs")
	err := l.node.Run(a.ctx, a.dir, root, a.Recipe)
	var files []string
	if err == nil {
		files, err = l.node.Results(a.dir)
	}
	l.mu.Lock()
	l.expire(a)
	if a.ctx.Err() == nil {
		if err != nil {
			log.Printf("attempt %s failed: %v", a.Attempt, err)
			a.State = "failed"
			a.cancel()
		} else {
			a.State = "ready"
			a.Files = files
		}
	}
	l.mu.Unlock()
	// Keep the sealed result only while the coordinator owns its lease.
	<-a.ctx.Done()
	l.mu.Lock()
	l.expire(a)
	l.mu.Unlock()
	l.finish(a)
}

func reply(w http.ResponseWriter, code int, s status) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(s)
}

// Interrupt a stalled upload/download on lease loss. The callback must not touch
// the response after the handler has returned.
func interruptIO(ctx context.Context, w http.ResponseWriter, reading bool) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		rc := http.NewResponseController(w)
		if reading {
			_ = rc.SetReadDeadline(time.Now())
		} else {
			_ = rc.SetWriteDeadline(time.Now())
		}
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

func (l *launcher) stage(w http.ResponseWriter, r *http.Request, a *attempt) {
	stop := interruptIO(a.ctx, w, true)
	err := l.node.Prepare(a.dir)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(filepath.Join(a.dir, "input", "source"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0444)
		if err == nil {
			h := sha256.New()
			var size int64
			size, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(r.Body, r.ContentLength))
			err = errors.Join(err, f.Close())
			if err == nil && (size != r.ContentLength || hex.EncodeToString(h.Sum(nil)) != a.sha) {
				err = errors.New("input mismatch")
			}
		}
	}
	stop()
	l.mu.Lock()
	l.expire(a)
	if err != nil || a.ctx.Err() != nil {
		if a.ctx.Err() == nil {
			a.State = "failed"
			a.cancel()
		}
		s := a.status
		l.mu.Unlock()
		go l.finish(a)
		reply(w, http.StatusUnprocessableEntity, s)
		return
	}
	a.State = "running"
	s := a.status
	l.mu.Unlock()
	go l.execute(a)
	reply(w, http.StatusAccepted, s)
}

func (l *launcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, recipe, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/attempts/"), "/")
	if !ok || !strings.HasPrefix(r.URL.Path, "/v1/attempts/") || r.URL.RawPath != "" ||
		!attemptPattern.MatchString(id) || l.cfg.Recipes[recipe] == "" {
		w.WriteHeader(404)
		return
	}
	file := ""
	if q := r.URL.RawQuery; q != "" {
		file = strings.TrimPrefix(q, "file=")
		if r.Method != "GET" || file == q || !filenamePattern.MatchString(file) {
			w.WriteHeader(400)
			return
		}
	}
	var lease time.Time
	sha := r.Header.Get("X-Input-SHA256")
	switch r.Method {
	case "PUT":
		var err error
		lease, err = time.Parse(time.RFC3339Nano, r.Header.Get("X-Lease-Until"))
		if err != nil || !lease.After(time.Now()) || time.Until(lease) > maxLease || !digestPattern.MatchString(sha) {
			w.WriteHeader(400)
			return
		}
		if r.ContentLength < 0 || r.ContentLength > l.cfg.InputMiB<<20 {
			w.WriteHeader(413)
			return
		}
	case "GET", "DELETE":
		if r.ContentLength != 0 {
			w.WriteHeader(400)
			return
		}
	default:
		w.WriteHeader(405)
		return
	}

	l.mu.Lock()
	if done, ok := l.recent[id]; ok {
		l.mu.Unlock()
		if done.Recipe != recipe || file != "" {
			w.WriteHeader(404)
			return
		}
		if r.Method == "PUT" {
			w.WriteHeader(409)
			return
		}
		reply(w, 200, done.status)
		return
	}
	a := l.active
	if a == nil || a.Attempt != id {
		if r.Method == "DELETE" {
			// A cancel on a separate connection can overtake the initial PUT.
			s := status{Attempt: id, Recipe: recipe, State: "canceled"}
			l.recent[id] = receipt{status: s, until: time.Now().Add(maxLease)}
			l.mu.Unlock()
			reply(w, 200, s)
			return
		}
		if r.Method != "PUT" || r.ContentLength == 0 {
			l.mu.Unlock()
			w.WriteHeader(404)
			return
		}
		if a != nil {
			l.mu.Unlock()
			w.WriteHeader(429)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), l.cfg.timeout())
		a = &attempt{status: status{Attempt: id, Recipe: recipe, State: "staging"}, dir: filepath.Join(workDir, id),
			sha: sha, ctx: ctx, cancel: cancel, lease: lease}
		l.active = a
		l.mu.Unlock()
		l.stage(w, r, a)
		return
	}
	if a.Recipe != recipe {
		l.mu.Unlock()
		w.WriteHeader(409)
		return
	}
	l.expire(a)
	switch r.Method {
	case "PUT":
		if a.sha != sha || a.ctx.Err() != nil {
			l.mu.Unlock()
			w.WriteHeader(409)
			return
		}
		if lease.After(a.lease) {
			a.lease = lease
		}
	case "DELETE":
		a.cancel()
		l.expire(a)
	case "GET":
		if file != "" {
			for _, name := range a.Files {
				if file == name && a.State == "ready" {
					a.downloads.Add(1)
					l.mu.Unlock()
					defer a.downloads.Done()
					l.send(w, a, file)
					return
				}
			}
			l.mu.Unlock()
			w.WriteHeader(404)
			return
		}
	}
	s := a.status
	l.mu.Unlock()
	reply(w, 200, s)
}

func (l *launcher) send(w http.ResponseWriter, a *attempt, file string) {
	f, err := os.Open(filepath.Join(a.dir, "output", file))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer f.Close()
	stop := interruptIO(a.ctx, w, false)
	defer stop()
	if a.ctx.Err() != nil {
		w.WriteHeader(410)
		return
	}
	info, err := f.Stat()
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if n, err := io.Copy(w, f); err != nil || n != info.Size() {
		panic(http.ErrAbortHandler)
	}
}
