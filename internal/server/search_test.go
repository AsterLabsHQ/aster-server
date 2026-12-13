package server

import (
	"bytes"
	"context"
	"log/slog"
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
)

type globalSearchHTTPStore struct {
	applicationHTTPTestStore
	caller       searchquery.Caller
	searchInput  searchquery.GlobalSearchInput
	suggestQuery string
	searchCalls  int
	suggestCalls int
	err          error
}

func (s *globalSearchHTTPStore) GlobalSearch(_ context.Context, caller searchquery.Caller, input searchquery.GlobalSearchInput) (searchquery.GlobalSearchResult, error) {
	s.caller, s.searchInput = caller, input
	s.searchCalls++
	total := 3
	return searchquery.GlobalSearchResult{Groups: []searchquery.SearchGroup{{
		Category: "work_items", Items: []searchquery.SearchItem{}, Total: &total, TotalIsLowerBound: true, NextCursor: "next-key",
	}}}, s.err
}

func (s *globalSearchHTTPStore) SuggestSearch(_ context.Context, caller searchquery.Caller, query string) (searchquery.GlobalSearchResult, error) {
	s.caller, s.suggestQuery = caller, query
	s.suggestCalls++
	return searchquery.GlobalSearchResult{Groups: []searchquery.SearchGroup{}}, s.err
}

func (s *globalSearchHTTPStore) RecentSearchItems(_ context.Context, caller searchquery.Caller) ([]searchquery.RecentSearchItem, error) {
	s.caller = caller
	return []searchquery.RecentSearchItem{}, s.err
}

func TestGlobalSearchHTTPTransport(t *testing.T) {
	var output bytes.Buffer
	repo := &globalSearchHTTPStore{}
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	server := testServer(t, repo, kratoshttp.Filter(AccessLogFilter(logger)))
	const keyword = "private-search-keyword"
	const body = `{"query":"` + keyword + `","categories":["work_items"],"spaceIds":["space"],"projectIds":["project"],
		"typeIds":["issue"],"creatorIds":["creator"],"participantIds":["participant"],
		"createdFrom":"2026-01-01T00:00:00Z","createdTo":"2026-03-01T00:00:00Z",
		"updatedFrom":"2026-02-01T00:00:00Z","updatedTo":"2026-04-01T00:00:00Z",
		"matchScopes":["title","comment"],"includeCompleted":true,"includeArchived":true,
		"limit":4,"cursors":{"work_items":"previous-cursor"}}`
	req := httptest.NewRequest(http.MethodPost, "/open/v1/search", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	instant := func(month time.Month) *time.Time {
		date := time.Date(2026, month, 1, 0, 0, 0, 0, time.UTC)
		return &date
	}
	want := searchquery.GlobalSearchInput{
		Query: keyword, Categories: []string{"work_items"}, SpaceIDs: []string{"space"}, ProjectIDs: []string{"project"},
		TypeIDs: []string{"issue"}, CreatorIDs: []string{"creator"}, ParticipantIDs: []string{"participant"},
		CreatedFrom: instant(time.January), CreatedTo: instant(time.March),
		UpdatedFrom: instant(time.February), UpdatedTo: instant(time.April),
		MatchScopes: []string{"title", "comment"}, IncludeCompleted: true, IncludeArchived: true,
		Limit: 4, Cursors: map[string]string{"work_items": "previous-cursor"},
	}
	if res.Code != http.StatusOK || !reflect.DeepEqual(repo.searchInput, want) ||
		repo.caller.Subject.TenantID() != "tenant" || repo.caller.Subject.MemberID() != "member" {
		t.Fatalf("search input or identity did not reach storage: %d %s %+v", res.Code, res.Body, repo.searchInput)
	}
	for _, field := range []string{`"groups":[`, `"category":"work_items"`, `"items":[]`, `"total":3`,
		`"totalIsLowerBound":true`, `"nextCursor":"next-key"`} {
		if !strings.Contains(res.Body.String(), field) {
			t.Errorf("missing %s in %s", field, res.Body)
		}
	}
	entry := decodeSingleAccessLog(t, &output)
	if entry["route"] != "/open/v1/search" || entry["request_id"] != res.Header().Get("X-Request-ID") ||
		strings.Contains(output.String(), keyword) || strings.Contains(output.String(), "previous-cursor") {
		t.Fatalf("search access log leaked input or lost request correlation: %s", &output)
	}
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("authenticated search response must not be cached")
	}
}

func TestGlobalSearchRejectsAmbiguousTransportBeforeStorage(t *testing.T) {
	repo := &globalSearchHTTPStore{}
	server := signedInTestServer(t, repo)
	for _, test := range []struct {
		name string
		body string
	}{
		{"missing query", `{"categories":[]}`},
		{"unknown property", `{"query":"secret","unexpected":1}`},
		{"wrong property case", `{"Query":"secret"}`},
		{"duplicate property", `{"query":"secret","query":"other"}`},
		{"null query", `{"query":null}`},
		{"nonstring query", `{"query":1}`},
		{"NUL query", `{"query":"secret\u0000"}`},
		{"invalid UTF-8", "{\"query\":\"\xff\"}"},
		{"null filter element", `{"query":"secret","typeIds":[null]}`},
		{"nonstrings in filter", `{"query":"secret","typeIds":[1]}`},
		{"null filter", `{"query":"secret","typeIds":null}`},
		{"wrong cursor type", `{"query":"secret","cursors":[]}`},
		{"numeric cursor", `{"query":"secret","cursors":{"work_items":1}}`},
		{"duplicate cursor", `{"query":"secret","cursors":{"work_items":"a","work_items":"b"}}`},
		{"null cursor", `{"query":"secret","cursors":{"work_items":null}}`},
		{"zero limit", `{"query":"secret","limit":0}`},
		{"invalid timestamp", `{"query":"secret","createdFrom":"yesterday"}`},
		{"nonboolean flag", `{"query":"secret","includeArchived":"true"}`},
		{"trailing JSON", `{"query":"secret"} {}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/open/v1/search", strings.NewReader(test.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			server.ServeHTTP(res, req)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) ||
				strings.Contains(res.Body.String(), "secret") || repo.searchCalls != 0 {
				t.Fatalf("invalid request reached storage or leaked its keyword: %d %s", res.Code, res.Body)
			}
		})
	}
}

func TestSuggestSearchHTTPTransportAndApplicationIdentity(t *testing.T) {
	var output bytes.Buffer
	repo := &globalSearchHTTPStore{}
	server := testServer(t, repo, kratoshttp.Filter(AccessLogFilter(slog.New(slog.NewJSONHandler(&output, nil)))))
	request := func(params, token string) *httptest.ResponseRecorder {
		t.Helper()
		output.Reset()
		req := httptest.NewRequest(http.MethodGet, "/open/v1/search:suggest"+params, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	for _, trial := range []struct{ params, query string }{
		{"", ""}, {"?q=", ""}, {"?q=%E6%8E%A5%E5%8F%A3+private-suggest-keyword", "接口 private-suggest-keyword"},
	} {
		res := request(trial.params, oauthTestAccessToken)
		if res.Code != http.StatusOK || repo.suggestQuery != trial.query || repo.caller.Subject.Kind() != authz.Installation ||
			repo.caller.Subject.TenantID() != "tenant" || repo.caller.Subject.InstallationID() != "installation" {
			t.Fatalf("suggestion storage received invalid identity or query: %d %s / %+v", res.Code, res.Body, repo.caller)
		}
		entry := decodeSingleAccessLog(t, &output)
		if entry["route"] != "/open/v1/search:suggest" || entry["actor_kind"] != "application" ||
			strings.Contains(output.String(), "private-suggest-keyword") {
			t.Fatalf("suggestion access log leaked query or lost route: %s", &output)
		}
	}
	for _, params := range []string{"?q=secret&q=other", "?extra=secret", "?q=%ff", "?q=%00", "?q=%nn"} {
		res := request(params, oauthTestAccessToken)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_query"`) ||
			strings.Contains(res.Body.String(), "secret") || repo.suggestCalls != 3 {
			t.Fatalf("invalid suggestion request reached storage or leaked its query: %d %s", res.Code, res.Body)
		}
	}
	if res := request("?q=secret", ""); res.Code != http.StatusUnauthorized || repo.suggestCalls != 3 {
		t.Fatalf("unauthenticated suggestion request reached storage: %d %s", res.Code, res.Body)
	}
	repo.err = &errs.Error{Code: "insufficient_scope", Message: "application scope required", Status: http.StatusForbidden}
	if res := request("?q=secret", oauthTestAccessToken); res.Code != http.StatusForbidden ||
		!strings.Contains(res.Body.String(), `"code":"insufficient_scope"`) || strings.Contains(res.Body.String(), "secret") {
		t.Fatalf("suggestion storage error was not mapped: %d %s", res.Code, res.Body)
	}
}
