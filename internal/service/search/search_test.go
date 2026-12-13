package search_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	searchapi "github.com/AsterLabsHQ/aster-server/internal/service/search"
)

type stubSearchReader struct {
	caller       searchquery.Caller
	searchInput  searchquery.GlobalSearchInput
	suggestQuery string
	searchCalls  int
	suggestCalls int
	recentCalls  int
	recentItems  []searchquery.RecentSearchItem
	err          error
}

type stubSearchWriter struct {
	subject authz.Subject
	reports []searchbiz.RecentSearchItemRef
	err     error
}

func (s *stubSearchWriter) RecordRecentSearchItem(_ context.Context, subject authz.Subject, ref searchbiz.RecentSearchItemRef) error {
	s.subject = subject
	s.reports = append(s.reports, ref)
	return s.err
}

func (s *stubSearchReader) GlobalSearch(_ context.Context, caller searchquery.Caller, input searchquery.GlobalSearchInput) (searchquery.GlobalSearchResult, error) {
	s.caller, s.searchInput = caller, input
	s.searchCalls++
	total := 1
	return searchquery.GlobalSearchResult{Groups: []searchquery.SearchGroup{{
		Category: querysearch.SearchWorkItems, Items: []searchquery.SearchItem{}, Total: &total,
	}}}, s.err
}

func (s *stubSearchReader) SuggestSearch(_ context.Context, caller searchquery.Caller, query string) (searchquery.GlobalSearchResult, error) {
	s.caller, s.suggestQuery = caller, query
	s.suggestCalls++
	return searchquery.GlobalSearchResult{Groups: []searchquery.SearchGroup{}}, s.err
}

func (s *stubSearchReader) RecentSearchItems(_ context.Context, caller searchquery.Caller) ([]searchquery.RecentSearchItem, error) {
	s.caller = caller
	s.recentCalls++
	return s.recentItems, s.err
}

const testSearchRequestID = "0123456789abcdef0123456789abcdef"

func mountTestSearchServer(t *testing.T, reader searchquery.Reader, writer searchbiz.Repo, caller searchquery.Caller, opts ...searchapi.Option) *kratoshttp.Server {
	t.Helper()
	allOpts := append([]searchapi.Option{searchapi.WithWriter(writer)}, opts...)
	h := searchapi.NewHandler(reader, allOpts...)
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	for _, route := range []searchapi.Route{
		h.RecentSearchItemsRoute(),
		h.RecordRecentSearchItemRoute(),
		h.GlobalSearchRoute(),
		h.SuggestSearchRoute(),
	} {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			ctx.Response().Header().Set("X-Request-ID", testSearchRequestID)
			return r.Handler(ctx, caller, testSearchRequestID)
		})
	}
	return srv
}

func TestSearchAdapterRoutesAndValidation(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant-1", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	reader := &stubSearchReader{}
	writer := &stubSearchWriter{}
	srv := mountTestSearchServer(t, reader, writer, searchquery.MemberCaller(subject))

	// Valid POST /open/v1/search
	req := httptest.NewRequest(http.MethodPost, "/open/v1/search", strings.NewReader(`{"query":"接口","categories":["work_items"],"limit":5}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || reader.searchCalls != 1 || reader.searchInput.Query != "接口" || reader.searchInput.Limit != 5 {
		t.Fatalf("valid global search failed: %d %s %+v", res.Code, res.Body, reader.searchInput)
	}

	// Reject query string on POST /open/v1/search
	req = httptest.NewRequest(http.MethodPost, "/open/v1/search?q=bad", strings.NewReader(`{"query":"接口"}`))
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("expected invalid_query on POST with query string: %d %s", res.Code, res.Body)
	}

	// Reject missing query / unknown field / zero limit / duplicate key
	for _, body := range []string{`{}`, `{"query":"x","extra":1}`, `{"query":"x","limit":0}`, `{"query":"a","query":"b"}`} {
		req = httptest.NewRequest(http.MethodPost, "/open/v1/search", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res = httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("body %s was not rejected with invalid_json: %d %s", body, res.Code, res.Body)
		}
	}
	if reader.searchCalls != 1 {
		t.Fatalf("invalid search requests reached reader: %d", reader.searchCalls)
	}

	// Suggest route validation
	req = httptest.NewRequest(http.MethodGet, "/open/v1/search:suggest?q=jkps", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || reader.suggestCalls != 1 || reader.suggestQuery != "jkps" {
		t.Fatalf("valid suggest failed: %d %s", res.Code, res.Body)
	}
	req = httptest.NewRequest(http.MethodGet, "/open/v1/search:suggest?q=a&q=b", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || reader.suggestCalls != 1 {
		t.Fatalf("duplicate q parameter not rejected: %d %s", res.Code, res.Body)
	}

	// Recent items route (empty returns {"items":[]}, query param rejected)
	req = httptest.NewRequest(http.MethodGet, "/open/v1/me/recent-items", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` || reader.recentCalls != 1 {
		t.Fatalf("empty recent items failed: %d %s", res.Code, res.Body)
	}
	req = httptest.NewRequest(http.MethodGet, "/open/v1/me/recent-items?limit=1", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || reader.recentCalls != 1 {
		t.Fatalf("recent items query param not rejected: %d %s", res.Code, res.Body)
	}

	// Error mapping preserves WWW-Authenticate on insufficient_scope
	reader.err = errs.Forbidden(errs.CodeInsufficientScope, "scope required")
	req = httptest.NewRequest(http.MethodGet, "/open/v1/search:suggest?q=test", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || res.Header().Get("WWW-Authenticate") != httperr.WWWAuthenticateInsufficientScope {
		t.Fatalf("insufficient_scope mapping failed: %d %q %s", res.Code, res.Header().Get("WWW-Authenticate"), res.Body)
	}

	// Verify route contract metadata matches authorization catalog
	h := searchapi.NewHandler(reader)
	wantScopes := [][]string{{"work_items:read"}, {"projects:read"}}
	if got := h.GlobalSearchRoute().Entry; got.Method != http.MethodPost || got.Path != "/open/v1/search" ||
		got.Credentials != authz.MemberOrInstallationCredentials || !reflect.DeepEqual(got.ApplicationScopes, wantScopes) {
		t.Fatalf("GlobalSearchRoute entry mismatch: %+v", got)
	}
	if got := h.SuggestSearchRoute().Entry; got.Method != http.MethodGet || got.Path != "/open/v1/search:suggest" ||
		got.Credentials != authz.MemberOrInstallationCredentials || !reflect.DeepEqual(got.ApplicationScopes, wantScopes) {
		t.Fatalf("SuggestSearchRoute entry mismatch: %+v", got)
	}
	if got := h.RecentSearchItemsRoute().Entry; got.Method != http.MethodGet || got.Path != "/open/v1/me/recent-items" ||
		got.Credentials != authz.MemberCredentials || len(got.ApplicationScopes) != 0 {
		t.Fatalf("RecentSearchItemsRoute entry mismatch: %+v", got)
	}
	if got := h.RecordRecentSearchItemRoute().Entry; got.Method != http.MethodPost || got.Path != "/open/v1/me/recent-items" ||
		got.Credentials != authz.MemberCredentials || len(got.ApplicationScopes) != 0 {
		t.Fatalf("RecordRecentSearchItemRoute entry mismatch: %+v", got)
	}

	// Valid POST /open/v1/me/recent-items
	const validUUID = "019b76da-a800-7000-8001-000000000001"
	for _, body := range []string{
		`{"kind":"work_item","id":"` + validUUID + `","projectId":"proj-1"}`,
		`{"kind":"view","id":"view-1","projectId":"proj-1"}`,
		`{"kind":"view","id":"panorama-1"}`,
		`{"kind":"dashboard","id":"` + validUUID + `"}`,
	} {
		req = httptest.NewRequest(http.MethodPost, "/open/v1/me/recent-items", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res = httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
			t.Fatalf("valid POST recent-items failed for %s: %d %s", body, res.Code, res.Body)
		}
	}
	wantReports := []searchbiz.RecentSearchItemRef{
		{Kind: "work_item", ID: validUUID, ProjectID: "proj-1"},
		{Kind: "view", ID: "view-1", ProjectID: "proj-1"},
		{Kind: "view", ID: "panorama-1"},
		{Kind: "dashboard", ID: validUUID},
	}
	if !reflect.DeepEqual(writer.reports, wantReports) || writer.subject != subject {
		t.Fatalf("writer reports mismatch: %+v / %+v", writer.reports, writer.subject)
	}

	// Reject query string, bad media type, invalid payloads, and map domain errors
	req = httptest.NewRequest(http.MethodPost, "/open/v1/me/recent-items?limit=1", strings.NewReader(`{"kind":"view","id":"v1"}`))
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("expected invalid_query on POST recent-items with query: %d %s", res.Code, res.Body)
	}
	for _, body := range []string{
		`{"kind":"chart","id":"` + validUUID + `"}`,
		`{"kind":"work_item","id":"` + validUUID + `"}`,
		`{"kind":"view","id":"v1","projectId":""}`,
		`{"kind":"view","id":"v1","extra":1}`,
	} {
		req = httptest.NewRequest(http.MethodPost, "/open/v1/me/recent-items", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res = httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("invalid recent-item body %s was not rejected: %d %s", body, res.Code, res.Body)
		}
	}
	if len(writer.reports) != len(wantReports) {
		t.Fatalf("invalid recent-item requests reached writer: %d", len(writer.reports))
	}
	writer.err = errs.Concealed("recent_item_not_found", "item unavailable")
	req = httptest.NewRequest(http.MethodPost, "/open/v1/me/recent-items", strings.NewReader(`{"kind":"view","id":"v1"}`))
	req.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"code":"recent_item_not_found"`) {
		t.Fatalf("recent-item domain error mapping failed: %d %s", res.Code, res.Body)
	}

	// Recent item serialization keeps flattened fields
	reader.err = nil
	reader.recentItems = []searchquery.RecentSearchItem{{
		SearchItem: searchquery.SearchItem{Kind: "view", ID: "v1", SpaceID: "s1", Title: "My View", MatchedScopes: []string{}},
		AccessedAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
	}}
	req = httptest.NewRequest(http.MethodGet, "/open/v1/me/recent-items", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"accessedAt":"2026-04-01T00:00:00Z"`) {
		t.Fatalf("recent item serialization failed: %d %s", res.Code, res.Body)
	}
}

func TestSearchTimeoutReturnsRegistered503(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant-1", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	const timeoutMessage = "搜索超时，请缩小搜索范围后重试"

	cases := []struct {
		name   string
		method string
		target string
		body   string
	}{
		{
			name:   "global search",
			method: http.MethodPost,
			target: "/open/v1/search",
			body:   `{"query":"接口","categories":["work_items"],"limit":5}`,
		},
		{
			name:   "suggest search",
			method: http.MethodGet,
			target: "/open/v1/search:suggest?q=jkps",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &stubSearchReader{
				err: errs.New(http.StatusServiceUnavailable, errs.CodeSearchTimeout, timeoutMessage),
			}
			var observedCodes []string
			loggedInternal := false
			srv := mountTestSearchServer(
				t,
				reader,
				nil,
				searchquery.MemberCaller(subject),
				searchapi.WithErrorCodeObserver(func(_ context.Context, code string) {
					observedCodes = append(observedCodes, code)
				}),
				searchapi.WithFailureLogger(func(_ context.Context, _ string, _ string, _ error) {
					loggedInternal = true
				}),
			)

			var bodyReader io.Reader
			if tc.body != "" {
				bodyReader = strings.NewReader(tc.body)
			}
			req := httptest.NewRequest(tc.method, tc.target, bodyReader)
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, req)

			if res.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusServiceUnavailable, res.Body)
			}
			var payload httperr.ResponseBody
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode error response: %v (%s)", err, res.Body)
			}
			if payload.Code != errs.CodeSearchTimeout {
				t.Fatalf("code = %q, want %q", payload.Code, errs.CodeSearchTimeout)
			}
			if payload.Message != timeoutMessage {
				t.Fatalf("message = %q, want %q", payload.Message, timeoutMessage)
			}
			if payload.Details != nil {
				t.Fatalf("details = %#v, want nil", payload.Details)
			}
			if payload.RequestID != testSearchRequestID {
				t.Fatalf("requestId = %q, want %q", payload.RequestID, testSearchRequestID)
			}
			if gotHeader := res.Result().Header.Get("X-Request-ID"); gotHeader != testSearchRequestID {
				t.Fatalf("X-Request-ID header = %q, want %q", gotHeader, testSearchRequestID)
			}
			if loggedInternal {
				t.Fatal("registered public 503 search_timeout must not be logged as an internal failure")
			}
			if !reflect.DeepEqual(observedCodes, []string{errs.CodeSearchTimeout}) {
				t.Fatalf("observed error codes = %v, want [%s]", observedCodes, errs.CodeSearchTimeout)
			}
		})
	}
}
