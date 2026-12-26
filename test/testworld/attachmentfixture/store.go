package attachmentfixture

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	filestoredata "github.com/AsterLabsHQ/aster-server/internal/data/filestore"
)

type multipart struct {
	key    string
	parts  map[int]filestore.Part
	bodies map[int][]byte
}

// Store issues random, expiring capabilities backed by a loopback HTTP server.
type Store struct {
	mu      sync.Mutex
	mux     *http.ServeMux
	baseURL string
	now     func() time.Time
	uploads map[string]*multipart
	objects map[string][]byte
}

func Open(t *testing.T, now func() time.Time) *Store {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &Store{mux: mux, baseURL: server.URL, now: now, uploads: map[string]*multipart{}, objects: map[string][]byte{}}
}

func (s *Store) sign(method string, ttl time.Duration, handle http.HandlerFunc) filestore.SignedRequest {
	path := "/" + uuid.NewString()
	until := s.now().UTC().Add(ttl)
	s.mux.HandleFunc(method+" "+path, func(w http.ResponseWriter, r *http.Request) {
		if !s.now().Before(until) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		handle(w, r)
	})
	return filestore.SignedRequest{URL: s.baseURL + path, ExpiresAt: until}
}

func (s *Store) Create(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := uuid.NewString()
	s.uploads[id] = &multipart{key: key, parts: map[int]filestore.Part{}, bodies: map[int][]byte{}}
	return id, nil
}

func (s *Store) ListUploads(_ context.Context, key string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, u := range s.uploads {
		if u.key == key {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *Store) PresignPart(_ context.Context, key, mpu string, part filestore.Part, ttl time.Duration) (filestore.SignedRequest, error) {
	return s.sign(http.MethodPut, ttl, func(w http.ResponseWriter, r *http.Request) {
		content, err := io.ReadAll(io.LimitReader(r.Body, part.SizeBytes+1))
		if err != nil || int64(len(content)) != part.SizeBytes || digest(content) != part.SHA256 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		u := s.uploads[mpu]
		if u == nil || u.key != key {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		p := part
		p.ETag = `"` + part.SHA256[:32] + `"`
		u.parts[p.Number] = p
		u.bodies[p.Number] = content
		w.Header().Set("ETag", p.ETag)
		w.WriteHeader(http.StatusOK)
	}), nil
}

func (s *Store) ListParts(_ context.Context, key, mpu string) ([]filestore.Part, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.uploads[mpu]
	if u == nil || u.key != key {
		return nil, filestore.ErrNotFound
	}
	var parts []filestore.Part
	for _, p := range u.parts {
		parts = append(parts, p)
	}
	slices.SortFunc(parts, func(a, b filestore.Part) int { return a.Number - b.Number })
	return parts, nil
}

func (s *Store) Complete(_ context.Context, key, mpu string, parts []filestore.Part) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.uploads[mpu]
	if u == nil || u.key != key {
		return filestore.ErrNotFound
	}
	var content []byte
	for _, p := range parts {
		if stored, ok := u.parts[p.Number]; !ok || stored.ETag != p.ETag {
			return filestore.ErrIntegrityMismatch
		}
		content = append(content, u.bodies[p.Number]...)
	}
	s.objects[key] = content
	delete(s.uploads, mpu)
	return nil
}

func (s *Store) Abort(_ context.Context, key, mpu string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.uploads[mpu]; u != nil && u.key == key {
		delete(s.uploads, mpu)
	}
	return nil
}

func (s *Store) Exists(_ context.Context, key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.objects[key]
	return ok, nil
}

func (s *Store) Verify(_ context.Context, key string, size int64, sha256Hex string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	content, ok := s.objects[key]
	if !ok {
		return "", filestore.ErrNotFound
	}
	actual := digest(content)
	if int64(len(content)) != size || (sha256Hex != "" && actual != sha256Hex) {
		return "", filestore.ErrIntegrityMismatch
	}
	return actual, nil
}

func (s *Store) PresignDownload(_ context.Context, key string) (filestore.SignedRequest, error) {
	return s.signGet(key, "application/octet-stream", "attachment"), nil
}

func (s *Store) PresignPreview(_ context.Context, key, contentType string) (filestore.SignedRequest, error) {
	return s.signGet(key, contentType, "inline"), nil
}

func (s *Store) signGet(key, contentType, disposition string) filestore.SignedRequest {
	return s.sign(http.MethodGet, filestoredata.DownloadTTL, func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		content, ok := s.objects[key]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", disposition)
		w.Header().Set("Cache-Control", "private, no-store")
		_, _ = w.Write(content)
	})
}

func (s *Store) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
	return nil
}

func (s *Store) DeleteDerived(_ context.Context, prefix string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.objects {
		if strings.HasPrefix(key, prefix) {
			delete(s.objects, key)
		}
	}
	return nil
}
