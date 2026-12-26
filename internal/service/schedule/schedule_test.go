package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

const (
	testParentID = "019573f3-3a72-7c90-8000-000000000001"
	testPeerID   = "019573f3-3a72-7c90-8000-000000000002"
)

type stubScheduleReader struct {
	page          schedulequery.Page
	lastCaller    viewsquery.Caller
	lastProjectID string
	lastViewID    string
	lastQuery     schedulequery.Query
	called        bool
	err           error
}

func (s *stubScheduleReader) QueryProjectViewSchedule(
	_ context.Context,
	caller viewsquery.Caller,
	projectID, viewID string,
	input schedulequery.Query,
) (schedulequery.Page, error) {
	s.called = true
	s.lastCaller = caller
	s.lastProjectID = projectID
	s.lastViewID = viewID
	s.lastQuery = input
	return s.page, s.err
}

func newTestScheduleServer(t *testing.T, reader schedulequery.Reader, caller viewsquery.Caller, opts ...Option) *kratoshttp.Server {
	t.Helper()
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	h := NewHandler(reader, opts...)
	route := h.QueryProjectViewScheduleRoute()
	root.Handle(route.Entry.Method, route.Entry.Path, func(ctx kratoshttp.Context) error {
		ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
		return route.Handler(ctx, caller, "0123456789abcdef0123456789abcdef")
	})
	return srv
}

func TestScheduleAdapterValidationErrorsAndCallerForwarding(t *testing.T) {
	const path = "/open/v1/projects/project/views/portfolio/records:query-schedule"
	const validDates = `"startDate":"2026-01-01","endDate":"2027-01-01"`
	rev := viewsquery.WorkItemRevision(strings.Repeat("a", 64))

	appSubj, err := authz.NewInstallationSubject("tenant-a", "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("schedule-test-token"))
	caller := viewsquery.InstallationCaller(appSubj, digest)

	stub := &stubScheduleReader{
		page: schedulequery.Page{
			TreePage: viewsquery.TreePage{
				Rows: []viewsquery.TreeRow{{
					ProjectID:  "project",
					Level:      2,
					ParentID:   testParentID,
					ChildCount: 1,
					Record: viewsquery.WorkItemQuerySnapshot{
						ID:          testPeerID,
						TypeID:      "story",
						Title:       "Item",
						Status:      "open",
						Values:      map[string]json.RawMessage{},
						AssigneeIDs: []string{},
						CreatedAt:   time.Unix(1700000000, 0).UTC(),
						Revision:    rev,
					},
				}},
			},
			Bars: []schedulequery.Bar{{
				Kind:             "work_item",
				ProjectID:        "project",
				RecordID:         testPeerID,
				Title:            "Item",
				Scheduled:        true,
				StartDate:        "2026-01-01",
				WorkItemRevision: rev,
			}},
			PeerBars:      []schedulequery.Bar{},
			Dependencies:  []schedulequery.Dependency{},
			CriticalPaths: []schedulequery.CriticalPath{},
		},
	}

	var observedCodes []string
	var loggedInternal bool
	srv := newTestScheduleServer(t, stub, caller,
		WithErrorCodeObserver(func(_ context.Context, code string) { observedCodes = append(observedCodes, code) }),
		WithFailureLogger(func(context.Context, string, string, error) { loggedInternal = true }),
	)

	// Unsupported media type
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{`+validDates+`}`))
	req.Header.Set("Content-Type", "text/plain")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusUnsupportedMediaType || !strings.Contains(res.Body.String(), `"code":"unsupported_media_type"`) || stub.called {
		t.Fatalf("wrong content-type accepted: %d %s", res.Code, res.Body)
	}

	// Validation rejections before reader
	for _, tc := range []struct {
		query, body, code string
	}{
		{"?limit=2", `{` + validDates + `}`, "invalid_query"},
		{"", `{"startDate":"2026-01-01"}`, "invalid_schedule_window"},
		{"", `{"startDate":"2026-1-01","endDate":"2026-02-01"}`, "invalid_schedule_window"},
		{"", `{"startDate":"2026-02-01","endDate":"2026-01-01"}`, "invalid_schedule_window"},
		{"", `{"startDate":"2026-01-01","endDate":"2036-01-09"}`, "invalid_schedule_window"},
		{"", `{"startDate":null,"endDate":"2026-01-01"}`, "invalid_json"},
		{"", `{"startDate":123,"endDate":"2026-01-01"}`, "invalid_json"},
		{"", `{"startDate":"2026-01-01","startDate":"2026-01-02","endDate":"2026-01-12"}`, "invalid_json"},
		{"", `{` + validDates + `,"parentLevel":1}`, "invalid_json"},
		{"", `{` + validDates + `,"parentId":"` + testParentID + `"}`, "invalid_json"},
		{"", `{` + validDates + `,"filter":{}}`, "invalid_json"},
	} {
		res = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, path+tc.query, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"`+tc.code+`"`) || stub.called {
			t.Fatalf("invalid input %s reached reader or got %d: %s", tc.body, res.Code, res.Body)
		}
	}

	// Happy path forwards caller + window + tree coordinates and preserves opaque revision twice (row + bar)
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(
		`{`+validDates+`,"parentId":"`+testParentID+`","parentLevel":1,"limit":2,"cursor":"opaque","expandDepth":3,"search":"范围"}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(res, req)
	body := res.Body.String()
	if res.Code != http.StatusOK || strings.Count(body, `"revision":"`+string(rev)+`"`) != 2 ||
		!strings.Contains(body, `"peerBars":[]`) || !strings.Contains(body, `"dependencies":[]`) || !strings.Contains(body, `"criticalPaths":[]`) {
		t.Fatalf("unexpected schedule response %d: %s", res.Code, body)
	}
	wantQuery := schedulequery.Query{
		StartDate: "2026-01-01",
		EndDate:   "2027-01-01",
		TreeQuery: viewsquery.TreeQuery{
			ParentID:    testParentID,
			ParentLevel: 1,
			Limit:       2,
			Cursor:      "opaque",
			ExpandDepth: 3,
			Search:      "范围",
		},
	}
	if stub.lastCaller.InstallationTokenDigest != digest || stub.lastProjectID != "project" || stub.lastViewID != "portfolio" || !reflect.DeepEqual(stub.lastQuery, wantQuery) {
		t.Fatalf("unexpected forwarded call: %+v", stub)
	}

	// Domain error mapping (404) & internal error masking (500)
	stub.err = errs.Concealed("view_not_found", "视图不存在或无法访问")
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{`+validDates+`}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"code":"view_not_found"`) {
		t.Fatalf("expected 404 view_not_found, got %d: %s", res.Code, res.Body)
	}

	stub.err = errors.New("connection broken")
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{`+validDates+`}`))
	req.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusInternalServerError || !loggedInternal || strings.Contains(res.Body.String(), "connection broken") {
		t.Fatalf("internal error leaked or not logged: %d %s logged=%v", res.Code, res.Body, loggedInternal)
	}
	if len(observedCodes) == 0 {
		t.Fatal("expected error code observer to be called")
	}

	// Nil reader returns masked 500
	nilSrv := newTestScheduleServer(t, nil, caller)
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{`+validDates+`}`))
	req.Header.Set("Content-Type", "application/json")
	nilSrv.ServeHTTP(res, req)
	if res.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for nil reader, got %d: %s", res.Code, res.Body)
	}
}
