package search

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func TestSearchPinyinQueryThreshold(t *testing.T) {
	cases := []struct {
		query string
		want  string
	}{
		{"a", ""},
		{"jk", ""},
		{"j k", ""},
		{"r c", ""},
		{"a  b", ""},
		{"jkp", "jkp"},
		{"j k p", "jkp"},
		{"jkps", "jkps"},
		{"j k p s", "jkps"},
		{"kou ping", "kouping"},
		{"j k!", ""},
		{"接口评审", ""},
	}
	for _, tc := range cases {
		if got := searchPinyinQuery(tc.query); got != tc.want {
			t.Errorf("searchPinyinQuery(%q) = %q, want %q", tc.query, got, tc.want)
		}
	}
}

func TestNormalizeGlobalSearchInputValidation(t *testing.T) {
	input := searchquery.GlobalSearchInput{Query: "  ＡＰＩ\t接口  "}
	if err := normalizeGlobalSearchInput(&input, false); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if input.Query != "api 接口" || input.Limit != 20 || !slices.Equal(input.Categories, searchCategories) || !slices.Equal(input.MatchScopes, searchMatchScopes) {
		t.Fatalf("unexpected normalized input: %+v", input)
	}

	suggestBlank := searchquery.GlobalSearchInput{Query: "   ", Limit: searchSuggestLimit, MatchScopes: []string{"title"}}
	if err := normalizeGlobalSearchInput(&suggestBlank, true); err != nil || suggestBlank.Query != "" {
		t.Fatalf("blank suggest input failed: %+v err=%v", suggestBlank, err)
	}

	bad := searchquery.GlobalSearchInput{Query: "   "}
	if err := normalizeGlobalSearchInput(&bad, false); !errs.HasCode(err, "invalid_search_query") {
		t.Fatalf("expected invalid_search_query, got %v", err)
	}

	tooLong := searchquery.GlobalSearchInput{Query: strings.Repeat("字", searchMaxQueryRunes+1)}
	if err := normalizeGlobalSearchInput(&tooLong, false); !errs.HasCode(err, "invalid_search_query") {
		t.Fatalf("expected invalid_search_query for long query, got %v", err)
	}

	dupCat := searchquery.GlobalSearchInput{Query: "ok", Categories: []string{SearchWorkItems, SearchWorkItems}}
	if err := normalizeGlobalSearchInput(&dupCat, false); !errs.HasCode(err, "invalid_search_filter") {
		t.Fatalf("expected invalid_search_filter for duplicate category, got %v", err)
	}

	t1 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	badRange := searchquery.GlobalSearchInput{Query: "ok", CreatedFrom: &t1, CreatedTo: &t0}
	if err := normalizeGlobalSearchInput(&badRange, false); !errs.HasCode(err, "invalid_search_range") {
		t.Fatalf("expected invalid_search_range, got %v", err)
	}

	badLimit := searchquery.GlobalSearchInput{Query: "ok", Limit: searchMaxPageSize + 1}
	if err := normalizeGlobalSearchInput(&badLimit, false); !errs.HasCode(err, "invalid_search_limit") {
		t.Fatalf("expected invalid_search_limit, got %v", err)
	}
}

func TestSearchCursorRoundTripAndScopeBinding(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant-a", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	input := searchquery.GlobalSearchInput{Query: "接口", Categories: []string{SearchWorkItems}, Limit: 10}
	scope, err := searchCursorScope(subject, input, SearchWorkItems)
	if err != nil {
		t.Fatal(err)
	}
	pos := searchPosition{
		Scope:     scope,
		Score:     4,
		UpdatedAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		Kind:      "work_item",
		ProjectID: "proj-1",
		ID:        "01961409-0ed9-720a-902a-100000000001",
	}
	encoded, err := encodeSearchPosition(pos)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeSearchPosition(encoded, scope)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if decoded != pos {
		t.Fatalf("decoded=%+v, want %+v", decoded, pos)
	}
	if _, err := decodeSearchPosition(encoded, "different-scope"); !errs.HasCode(err, "invalid_search_cursor") {
		t.Fatalf("expected invalid_search_cursor for mismatched scope, got %v", err)
	}
}

func TestRenderSearchSnippetDirectAndPinyin(t *testing.T) {
	direct := renderSearchSnippet("前言 共用词 结尾", "共用词", true)
	if direct.Text != "前言 共用词 结尾" || !slices.Equal(direct.Highlights, []searchquery.SearchHighlight{{Start: 3, End: 6}}) {
		t.Fatalf("unexpected direct snippet: %+v", direct)
	}
	phonetic := renderSearchSnippet("接口评审", "kou ping", false)
	if phonetic.Text != "接口评审" || !slices.Equal(phonetic.Highlights, []searchquery.SearchHighlight{{Start: 1, End: 3}}) {
		t.Fatalf("unexpected phonetic snippet: %+v", phonetic)
	}
}

func TestSearchResourceAPIPaths(t *testing.T) {
	cases := []struct {
		item searchquery.SearchItem
		app  bool
		want string
	}{
		{searchquery.SearchItem{Kind: "work_item", ProjectID: "p1", ID: "r1"}, false, "/open/v1/projects/p1/records/r1"},
		{searchquery.SearchItem{Kind: "work_item", ProjectID: "p1", ID: "r1", Archived: true}, false, "/open/v1/projects/p1/records/archived"},
		{searchquery.SearchItem{Kind: "project", ProjectID: "p1", ID: "p1"}, false, "/open/v1/projects/p1/workspace"},
		{searchquery.SearchItem{Kind: "project", ProjectID: "p1", ID: "p1"}, true, "/open/v1/projects"},
		{searchquery.SearchItem{Kind: "view", ProjectID: "p1", ID: "v1"}, false, "/open/v1/projects/p1/views/v1"},
		{searchquery.SearchItem{Kind: "view", ID: "pv1"}, false, "/open/v1/panorama-views/pv1"},
		{searchquery.SearchItem{Kind: "dashboard", ID: "b1"}, false, "/open/v1/metric-boards/b1"},
		{searchquery.SearchItem{Kind: "chart", ProjectID: "p1", OwnerKind: "project_view", OwnerID: "v1", ID: "c1"}, false, "/open/v1/projects/p1/views/v1/charts/c1"},
		{searchquery.SearchItem{Kind: "chart", OwnerKind: "panorama_view", OwnerID: "pv1", ID: "c1"}, false, "/open/v1/panorama-views/pv1/charts/c1"},
		{searchquery.SearchItem{Kind: "chart", OwnerKind: "metric_board", OwnerID: "b1", ID: "c1"}, false, "/open/v1/metric-boards/b1/charts/c1"},
	}
	for _, tc := range cases {
		if got := tc.item.ResourceAPIPath(tc.app); got != tc.want {
			t.Errorf("resourceAPIPath(%+v, app=%t) = %q, want %q", tc.item, tc.app, got, tc.want)
		}
	}
}

func TestNilServiceAndRecentItemApplicationGuard(t *testing.T) {
	var svc *Service
	if _, err := svc.GlobalSearch(t.Context(), searchquery.Caller{}, searchquery.GlobalSearchInput{Query: "test"}); err == nil {
		t.Fatal("expected error from nil Service.GlobalSearch")
	}
	if _, err := svc.RecentSearchItems(t.Context(), searchquery.Caller{}); err == nil {
		t.Fatal("expected error from nil Service.RecentSearchItems")
	}
	inst, err := authz.NewInstallationSubject("tenant", "app", "inst")
	if err != nil {
		t.Fatal(err)
	}
	nonNil := &Service{}
	if _, err := nonNil.RecentSearchItems(t.Context(), searchquery.InstallationCaller(inst, [32]byte{1})); err == nil {
		t.Fatal("expected error for nil tx")
	}
	// Verify error code helper statuses match contract.
	if mapped := httperr.MapHTTP(invalidApplicationToken()); mapped.Status != http.StatusUnauthorized {
		t.Fatalf("unexpected status for invalidApplicationToken: %+v", mapped)
	}
	if mapped := httperr.MapHTTP(applicationOperationForbidden()); mapped.Status != http.StatusForbidden {
		t.Fatalf("unexpected status for applicationOperationForbidden: %+v", mapped)
	}
	if mapped := httperr.MapHTTP(tenantMembershipRequired()); mapped.Status != http.StatusForbidden {
		t.Fatalf("unexpected status for tenantMembershipRequired: %+v", mapped)
	}
}
