package views

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

type stubViewsReader struct {
	list          []viewsquery.ProjectViewSettings
	view          viewsquery.ProjectViewSettings
	page          viewsquery.TreePage
	lastCaller    viewsquery.Caller
	lastProjectID string
	lastViewID    string
	lastTreeQuery viewsquery.TreeQuery
	err           error
}

func (s *stubViewsReader) Views(_ context.Context, subject authz.Subject, projectID string) ([]viewsquery.ProjectViewSettings, error) {
	s.lastCaller = viewsquery.MemberCaller(subject)
	s.lastProjectID = projectID
	return s.list, s.err
}

func (s *stubViewsReader) View(_ context.Context, subject authz.Subject, projectID, viewID string) (viewsquery.ProjectViewSettings, error) {
	s.lastCaller = viewsquery.MemberCaller(subject)
	s.lastProjectID = projectID
	s.lastViewID = viewID
	return s.view, s.err
}

func (s *stubViewsReader) QueryProjectViewTree(_ context.Context, caller viewsquery.Caller, projectID, viewID string, input viewsquery.TreeQuery) (viewsquery.TreePage, error) {
	s.lastCaller = caller
	s.lastProjectID = projectID
	s.lastViewID = viewID
	s.lastTreeQuery = input
	return s.page, s.err
}

func newTestViewsServer(t *testing.T, reader viewsquery.Reader, caller viewsquery.Caller, opts ...Option) *kratoshttp.Server {
	t.Helper()
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	h := NewHandler(reader, opts...)
	for _, route := range []Route{h.ListViewsRoute(), h.GetViewRoute(), h.QueryProjectViewTreeRoute()} {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
			return r.Handler(ctx, caller, "0123456789abcdef0123456789abcdef")
		})
	}
	return srv
}

func TestViewsAdapterRoutesValidationAndErrors(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	stub := &stubViewsReader{
		list: []viewsquery.ProjectViewSettings{{
			SavedView: viewsquery.SavedView{
				ViewInput: viewsquery.ViewInput{Name: "All", Visibility: "shared", Mode: "list"},
				ID:        "view-1",
				CanQuery:  true,
			},
			Revision: viewsquery.ProjectViewSettingsRevision(strings.Repeat("a", 64)),
		}},
		view: viewsquery.ProjectViewSettings{
			SavedView: viewsquery.SavedView{
				ViewInput: viewsquery.ViewInput{Name: "Tree", Visibility: "shared", Mode: "tree"},
				ID:        "view-tree",
				CanQuery:  true,
			},
			Revision: viewsquery.ProjectViewSettingsRevision(strings.Repeat("b", 64)),
		},
		page: viewsquery.TreePage{
			Rows: []viewsquery.TreeRow{{
				Record: viewsquery.WorkItemQuerySnapshot{
					ID:          "019573f3-3a72-7c90-8000-000000000001",
					TypeID:      "requirement",
					Title:       "Root item",
					Status:      "open",
					Values:      map[string]json.RawMessage{},
					AssigneeIDs: []string{},
					CreatedAt:   time.Unix(1700000000, 0).UTC(),
					Revision:    viewsquery.WorkItemRevision(strings.Repeat("c", 64)),
				},
				ProjectID: "proj-1",
				Level:     1,
			}},
			ConfigRevision: 7,
		},
	}
	var observedCodes []string
	var loggedInternal bool
	srv := newTestViewsServer(t, stub, viewsquery.MemberCaller(member),
		WithErrorCodeObserver(func(_ context.Context, code string) { observedCodes = append(observedCodes, code) }),
		WithFailureLogger(func(context.Context, string, string, error) { loggedInternal = true }),
	)

	// List views
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/views", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"items":[{`) || !strings.Contains(res.Body.String(), `"id":"view-1"`) {
		t.Fatalf("list failed: %d %s", res.Code, res.Body)
	}
	if stub.lastProjectID != "proj-1" {
		t.Fatalf("unexpected projectId: %q", stub.lastProjectID)
	}

	// Empty list returns [] instead of null
	stub.list = nil
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/views", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("empty list failed: %d %s", res.Code, res.Body)
	}

	// Get view
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/views/view-tree", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"id":"view-tree"`) {
		t.Fatalf("get view failed: %d %s", res.Code, res.Body)
	}

	// Query tree happy path
	res = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views/view-tree/records:query-tree",
		strings.NewReader(`{"limit":25,"expandDepth":2,"search":"root"}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"Root item"`) || stub.lastTreeQuery.Limit != 25 || stub.lastTreeQuery.ExpandDepth != 2 {
		t.Fatalf("query tree failed: %d %s %+v", res.Code, res.Body, stub.lastTreeQuery)
	}

	// Reject query string parameters on query-tree
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views/view-tree/records:query-tree?limit=10", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("query string accepted: %d %s", res.Code, res.Body)
	}

	// Reject unsupported media type
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views/view-tree/records:query-tree", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "text/plain")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusUnsupportedMediaType || !strings.Contains(res.Body.String(), `"code":"unsupported_media_type"`) {
		t.Fatalf("wrong content-type accepted: %d %s", res.Code, res.Body)
	}

	// Reject mismatched parentId / parentLevel, explicit null, duplicate keys, unknown keys
	for _, body := range []string{
		`{"parentId":"019573f3-3a72-7c90-8000-000000000001"}`,
		`{"parentLevel":1}`,
		`{"limit":null}`,
		`{"limit":10,"limit":20}`,
		`{"unknown":true}`,
		`{"limit":101}`,
		`{"expandDepth":11}`,
		`{"parentId":"not-a-uuidv7","parentLevel":1}`,
	} {
		res = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views/view-tree/records:query-tree", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid body %s accepted: %d %s", body, res.Code, res.Body)
		}
	}

	// Domain error mapping (404 concealed) and internal error masking (500)
	stub.err = errs.Concealed("view_not_found", "视图不存在或无法访问")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/views/missing", nil))
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"code":"view_not_found"`) {
		t.Fatalf("not found failed: %d %s", res.Code, res.Body)
	}

	stub.err = errors.New("db connection reset")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/projects/proj-1/views", nil))
	if res.Code != http.StatusInternalServerError || !loggedInternal || strings.Contains(res.Body.String(), "db connection reset") {
		t.Fatalf("internal error leaked or not logged: %d %s logged=%v", res.Code, res.Body, loggedInternal)
	}
	if len(observedCodes) == 0 {
		t.Fatal("expected error code observer to be called")
	}

	// Installation caller preserves token digest
	appSubject, err := authz.NewInstallationSubject("tenant-a", "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("fixture-app-digest"))
	stub.err = nil
	appSrv := newTestViewsServer(t, stub, viewsquery.InstallationCaller(appSubject, digest))
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj-1/views/view-tree/records:query-tree", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	appSrv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || stub.lastCaller.InstallationTokenDigest != digest {
		t.Fatalf("installation caller failed: %d digest match=%v", res.Code, stub.lastCaller.InstallationTokenDigest == digest)
	}
}
