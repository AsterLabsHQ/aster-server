package panorama

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	querypanorama "ones.local/backend/internal/app/query/panorama"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

type stubReader struct {
	viewPage    querypanorama.ViewPage
	timeline    querypanorama.PanoramaWorkloadTimelinePage
	spacePage   querypanorama.WorkloadTimelinePage
	navigation  querypanorama.WorkloadNavigation
	sourceOpts  querypanorama.WorkloadSourceOptions
	err         error
	lastSubject authz.Subject
	lastID      string
}

func (s *stubReader) QueryPanoramaView(_ context.Context, subject authz.Subject, viewID string, _ querypanorama.ViewQueryInput) (querypanorama.ViewPage, error) {
	s.lastSubject, s.lastID = subject, viewID
	return s.viewPage, s.err
}

func (s *stubReader) QueryPanoramaWorkloadTimeline(_ context.Context, subject authz.Subject, viewID string, _ querypanorama.WorkloadTimelineInput) (querypanorama.PanoramaWorkloadTimelinePage, error) {
	s.lastSubject, s.lastID = subject, viewID
	return s.timeline, s.err
}

func (s *stubReader) QuerySpaceWorkloadTimeline(_ context.Context, subject authz.Subject, spaceID string, _ querypanorama.WorkloadTimelineInput) (querypanorama.WorkloadTimelinePage, error) {
	s.lastSubject, s.lastID = subject, spaceID
	return s.spacePage, s.err
}

func (s *stubReader) PanoramaWorkloadNavigation(_ context.Context, subject authz.Subject, spaceID string) (querypanorama.WorkloadNavigation, error) {
	s.lastSubject, s.lastID = subject, spaceID
	return s.navigation, s.err
}

func (s *stubReader) PanoramaWorkloadSourceOptions(_ context.Context, subject authz.Subject, projectID string) (querypanorama.WorkloadSourceOptions, error) {
	s.lastSubject, s.lastID = subject, projectID
	return s.sourceOpts, s.err
}

func newTestRouter(t *testing.T, reader Reader) http.Handler {
	t.Helper()
	server := kratoshttp.NewServer()
	subject, err := authz.NewMemberSubject("tenant-1", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(reader)
	routes := []Route{
		h.QueryPanoramaViewRoute(),
		h.QueryPanoramaWorkloadTimelineRoute(),
		h.PanoramaWorkloadNavigationRoute(),
		h.QuerySpaceWorkloadTimelineRoute(),
		h.PanoramaWorkloadSourceOptionsRoute(),
	}
	root := server.Route("/")
	for _, route := range routes {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			return r.Handler(ctx, subject, "req-1")
		})
	}
	return server
}

func TestPanoramaAdapterRoutesAreMemberOnly(t *testing.T) {
	h := NewHandler(&stubReader{})
	for _, route := range []Route{
		h.QueryPanoramaViewRoute(),
		h.QueryPanoramaWorkloadTimelineRoute(),
		h.PanoramaWorkloadNavigationRoute(),
		h.QuerySpaceWorkloadTimelineRoute(),
		h.PanoramaWorkloadSourceOptionsRoute(),
	} {
		if route.Entry.Credentials != authz.MemberCredentials {
			t.Fatalf("%s %s credentials = %v, want MemberCredentials", route.Entry.Method, route.Entry.Path, route.Entry.Credentials)
		}
		if len(route.Entry.ApplicationScopes) != 0 {
			t.Fatalf("%s %s must not declare application scopes", route.Entry.Method, route.Entry.Path)
		}
	}
}

func TestPanoramaAdapterAllFiveRoutes(t *testing.T) {
	reader := &stubReader{
		viewPage: querypanorama.ViewPage{ViewRevision: "rev-1"},
		timeline: querypanorama.PanoramaWorkloadTimelinePage{
			ViewRevision: "rev-2",
			WorkloadTimelinePage: querypanorama.WorkloadTimelinePage{
				Days: []querypanorama.WorkCalendarDay{}, Members: []querypanorama.WorkloadTimelineMember{}, Items: []querypanorama.WorkloadTimelineItem{},
			},
		},
		spacePage: querypanorama.WorkloadTimelinePage{
			Days: []querypanorama.WorkCalendarDay{}, Members: []querypanorama.WorkloadTimelineMember{}, Items: []querypanorama.WorkloadTimelineItem{},
		},
		sourceOpts: querypanorama.WorkloadSourceOptions{
			ProjectID: "proj-1", ProjectName: "P1", Types: []querypanorama.WorkloadSourceOption{{TypeID: "t1", Name: "T1"}},
		},
	}
	router := newTestRouter(t, reader)

	req := httptest.NewRequest(http.MethodPost, "/open/v1/panorama-views/v1/records:query", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || reader.lastID != "v1" || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("query panorama view failed: %d %s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodPost, "/open/v1/panorama-views/v2/workload-timeline:query",
		strings.NewReader(`{"dateRange":{"startDate":"2026-11-30","endDate":"2026-12-01"}}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || reader.lastID != "v2" {
		t.Fatalf("query panorama workload timeline failed: %d %s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodPost, "/open/v1/spaces/s1/workload-timeline:query",
		strings.NewReader(`{"scope":"team","memberIds":["m1"],"dateRange":{"startDate":"2026-11-30","endDate":"2026-12-01"}}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || reader.lastID != "s1" {
		t.Fatalf("query space workload timeline failed: %d %s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodGet, "/open/v1/spaces/s2/workload-navigation", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || reader.lastID != "s2" ||
		!strings.Contains(rec.Body.String(), `"system":[]`) || !strings.Contains(rec.Body.String(), `"personal":[]`) {
		t.Fatalf("workload navigation failed: %d %s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/workload-source-options", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || reader.lastID != "proj-1" ||
		!strings.Contains(rec.Body.String(), `"scheduleKinds":[]`) || !strings.Contains(rec.Body.String(), `"nodes":[]`) {
		t.Fatalf("workload source options failed: %d %s", rec.Code, rec.Body)
	}

	reader.err = errs.Concealed("panorama_view_not_found", "not found")
	req = httptest.NewRequest(http.MethodPost, "/open/v1/panorama-views/v1/records:query", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":"panorama_view_not_found"`) {
		t.Fatalf("expected 404 concealed error, got %d %s", rec.Code, rec.Body)
	}

	if err := ValidateWorkloadTimelineDefaultsJSON(json.RawMessage(`{"scope":"personal"}`)); err != nil {
		t.Fatalf("valid defaults rejected: %v", err)
	}
	if err := ValidateWorkloadTimelineDefaultsJSON(json.RawMessage(`{"memberIds":["m1"]}`)); err == nil {
		t.Fatal("memberIds without team scope should be rejected")
	}
}
