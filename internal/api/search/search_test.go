package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	searchapi "ones.local/backend/internal/api/search"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
	querysearch "ones.local/backend/internal/query/search"
)

type stubSearchReader struct {
	caller       querysearch.Caller
	searchInput  querysearch.GlobalSearchInput
	suggestQuery string
	searchCalls  int
	suggestCalls int
	recentCalls  int
	recentItems  []querysearch.RecentSearchItem
	err          error
}

func (s *stubSearchReader) GlobalSearch(_ context.Context, caller querysearch.Caller, input querysearch.GlobalSearchInput) (querysearch.GlobalSearchResult, error) {
	s.caller, s.searchInput = caller, input
	s.searchCalls++
	total := 1
	return querysearch.GlobalSearchResult{Groups: []querysearch.SearchGroup{{
		Category: querysearch.SearchWorkItems, Items: []querysearch.SearchItem{}, Total: &total,
	}}}, s.err
}

func (s *stubSearchReader) SuggestSearch(_ context.Context, caller querysearch.Caller, query string) (querysearch.GlobalSearchResult, error) {
	s.caller, s.suggestQuery = caller, query
	s.suggestCalls++
	return querysearch.GlobalSearchResult{Groups: []querysearch.SearchGroup{}}, s.err
}

func (s *stubSearchReader) RecentSearchItems(_ context.Context, caller querysearch.Caller) ([]querysearch.RecentSearchItem, error) {
	s.caller = caller
	s.recentCalls++
	return s.recentItems, s.err
}

func mountTestSearchServer(t *testing.T, reader searchapi.Reader, caller querysearch.Caller) *kratoshttp.Server {
	t.Helper()
	h := searchapi.NewHandler(reader)
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	for _, route := range []searchapi.Route{
		h.RecentSearchItemsRoute(),
		h.GlobalSearchRoute(),
		h.SuggestSearchRoute(),
	} {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			return r.Handler(ctx, caller, "req-test")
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
	srv := mountTestSearchServer(t, reader, querysearch.MemberCaller(subject))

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
	if res.Code != http.StatusForbidden || res.Header().Get("WWW-Authenticate") != errs.WWWAuthenticateInsufficientScope {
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

	// Recent item serialization keeps flattened fields
	reader.err = nil
	reader.recentItems = []querysearch.RecentSearchItem{{
		SearchItem: querysearch.SearchItem{Kind: "view", ID: "v1", SpaceID: "s1", Title: "My View", MatchedScopes: []string{}},
		AccessedAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
	}}
	req = httptest.NewRequest(http.MethodGet, "/open/v1/me/recent-items", nil)
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"accessedAt":"2026-04-01T00:00:00Z"`) {
		t.Fatalf("recent item serialization failed: %d %s", res.Code, res.Body)
	}
}
