package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
)

const (
	recentSearchItemPath        = "/open/v1/me/recent-items"
	maxRecentSearchItemTestBody = 4 << 10
)

type recentSearchHTTPStore struct {
	applicationHTTPTestStore
	caller    searchquery.Caller
	subject   authz.Subject
	reports   []searchbiz.RecentSearchItemRef
	items     []searchquery.RecentSearchItem
	readCalls int
	err       error
}

func (s *recentSearchHTTPStore) RecordRecentSearchItem(_ context.Context, subject authz.Subject, ref searchbiz.RecentSearchItemRef) error {
	s.subject = subject
	s.reports = append(s.reports, ref)
	return s.err
}

func (s *recentSearchHTTPStore) GlobalSearch(_ context.Context, caller searchquery.Caller, _ searchquery.GlobalSearchInput) (searchquery.GlobalSearchResult, error) {
	s.caller = caller
	return searchquery.GlobalSearchResult{Groups: []searchquery.SearchGroup{}}, s.err
}

func (s *recentSearchHTTPStore) RecentSearchItems(_ context.Context, caller searchquery.Caller) ([]searchquery.RecentSearchItem, error) {
	s.caller = caller
	s.readCalls++
	return s.items, s.err
}

func (s *recentSearchHTTPStore) SuggestSearch(_ context.Context, caller searchquery.Caller, query string) (searchquery.GlobalSearchResult, error) {
	s.caller = caller
	result := searchquery.GlobalSearchResult{Groups: []searchquery.SearchGroup{}}
	if caller.Subject.Kind() != authz.Installation && strings.TrimSpace(query) == "" {
		result.RecentItems = &s.items
	}
	return result, s.err
}

func doRecentSearchRequest(server http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	return res
}

func TestRecentSearchItemsHTTPTransport(t *testing.T) {
	repo := &recentSearchHTTPStore{}
	server := testServer(t, repo)
	for _, body := range []string{
		`{"kind":"work_item","id":"` + httpTestRecordID + `","projectId":"project"}`,
		`{"kind":"view","id":"project-view","projectId":"project"}`,
		`{"kind":"view","id":"panorama-view"}`,
		`{"kind":"dashboard","id":"` + httpTestRecordID + `"}`,
	} {
		res := doRecentSearchRequest(server, http.MethodPost, recentSearchItemPath, testToken, body)
		if res.Code != http.StatusNoContent || res.Body.Len() != 0 || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("report returned %d %s", res.Code, res.Body)
		}
	}
	want := []searchbiz.RecentSearchItemRef{
		{Kind: "work_item", ID: httpTestRecordID, ProjectID: "project"},
		{Kind: "view", ID: "project-view", ProjectID: "project"},
		{Kind: "view", ID: "panorama-view"},
		{Kind: "dashboard", ID: httpTestRecordID},
	}
	if !reflect.DeepEqual(repo.reports, want) || repo.subject.MemberID() != "member" || repo.subject.TenantID() != "tenant" {
		t.Fatalf("recent item references or actor changed at the boundary: %+v / %+v", repo.reports, repo.subject)
	}

	res := doRecentSearchRequest(server, http.MethodGet, recentSearchItemPath, testToken, "")
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `{"items":[]}` {
		t.Fatalf("empty recent reads must return a list: %d %s", res.Code, res.Body)
	}
	at := time.Date(2026, time.December, 2, 4, 0, 0, 0, time.UTC)
	repo.items = []searchquery.RecentSearchItem{{SearchItem: searchquery.SearchItem{
		Kind: "view", ID: "panorama-view", SpaceID: "space", Title: "All items",
		APIPath: "/open/v1/panorama-views/panorama-view", MatchedScopes: []string{},
		Snippet: searchquery.SearchSnippet{Highlights: []searchquery.SearchHighlight{}},
	}, AccessedAt: at}}
	res = doRecentSearchRequest(server, http.MethodGet, recentSearchItemPath, testToken, "")
	var decoded struct {
		Items []searchquery.RecentSearchItem `json:"items"`
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &decoded) != nil ||
		len(decoded.Items) != 1 || !decoded.Items[0].AccessedAt.Equal(at) || decoded.Items[0].ID != "panorama-view" ||
		decoded.Items[0].APIPath != "/open/v1/panorama-views/panorama-view" {
		t.Fatalf("recent item lost flattened metadata: %d %s", res.Code, res.Body)
	}
}

func TestRecentSearchItemTransportRejectsInvalidAndApplicationCalls(t *testing.T) {
	repo := &recentSearchHTTPStore{}
	server := testServer(t, repo)
	for _, trial := range []struct {
		name, body string
	}{
		{"missing kind", `{"id":"view"}`},
		{"missing id", `{"kind":"view"}`},
		{"unknown kind", `{"kind":"chart","id":"view"}`},
		{"invalid view ID", `{"kind":"view","id":"bad id"}`},
		{"invalid work item UUID", `{"kind":"work_item","id":"legacy-record","projectId":"project"}`},
		{"missing work item project", `{"kind":"work_item","id":"` + httpTestRecordID + `"}`},
		{"null project ID", `{"kind":"view","id":"view","projectId":null}`},
		{"empty project ID", `{"kind":"view","id":"view","projectId":""}`},
		{"invalid project ID", `{"kind":"view","id":"view","projectId":"bad id"}`},
		{"invalid dashboard UUID", `{"kind":"dashboard","id":"board"}`},
		{"wrong property case", `{"Kind":"view","id":"view"}`},
		{"duplicate reference field", `{"kind":"view","id":"view","id":"duplicate"}`},
		{"caller-selected timestamp", `{"kind":"view","id":"view","accessedAt":"2026-12-02T10:00:00Z"}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			res := doRecentSearchRequest(server, http.MethodPost, recentSearchItemPath, testToken, trial.body)
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
				t.Fatalf("invalid reference returned %d %s", res.Code, res.Body)
			}
		})
	}
	const good = `{"kind":"view","id":"view"}`
	if res := doRecentSearchRequest(server, http.MethodPost, recentSearchItemPath, testToken, strings.Repeat(" ", maxRecentSearchItemTestBody)+good); res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized reference returned %d %s", res.Code, res.Body)
	}
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		if res := doRecentSearchRequest(server, method, recentSearchItemPath+"?limit=5", testToken, good); res.Code != http.StatusBadRequest ||
			!strings.Contains(res.Body.String(), `"code":"invalid_query"`) {
			t.Fatalf("unexpected query on %s returned %d %s", method, res.Code, res.Body)
		}
		if res := doRecentSearchRequest(server, method, recentSearchItemPath, oauthTestAccessToken, good); res.Code != http.StatusForbidden ||
			!strings.Contains(res.Body.String(), `"code":"application_operation_forbidden"`) {
			t.Fatalf("application %s returned %d %s", method, res.Code, res.Body)
		}
	}
	if len(repo.reports) != 0 || repo.readCalls != 0 {
		t.Fatalf("requests rejected by transport must not reach storage: %+v", repo.reports)
	}
	repo.err = &errs.Error{Code: "recent_item_not_found", Message: "item unavailable", Status: http.StatusNotFound}
	if res := doRecentSearchRequest(server, http.MethodPost, recentSearchItemPath, testToken, good); res.Code != http.StatusNotFound ||
		!strings.Contains(res.Body.String(), `"code":"recent_item_not_found"`) {
		t.Fatalf("recent item storage error returned %d %s", res.Code, res.Body)
	}
}

func TestBlankSearchSuggestionTransportsRecentItems(t *testing.T) {
	repo := &recentSearchHTTPStore{items: []searchquery.RecentSearchItem{}}
	server := testServer(t, repo)
	for _, trial := range []struct {
		query, token, want string
	}{
		{"", testToken, `{"groups":[],"recentItems":[]}`},
		{"?q=++", testToken, `{"groups":[],"recentItems":[]}`},
		{"?q=active", testToken, `{"groups":[]}`},
		{"", oauthTestAccessToken, `{"groups":[]}`},
	} {
		res := doRecentSearchRequest(server, http.MethodGet, "/open/v1/search:suggest"+trial.query, trial.token, "")
		if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != trial.want {
			t.Fatalf("suggest payload for %q returned %d %s", trial.query, res.Code, res.Body)
		}
	}
}
