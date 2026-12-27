package search

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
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
	decoded, err := decodeSearchPosition(encoded, scope, SearchWorkItems)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if decoded != pos {
		t.Fatalf("decoded=%+v, want %+v", decoded, pos)
	}
	if _, err := decodeSearchPosition(encoded, scope, SearchProjects); !errs.HasCode(err, "invalid_search_cursor") {
		t.Fatalf("accepted a work item position for projects: %v", err)
	}
	if _, err := decodeSearchPosition(encoded, "different-scope", SearchWorkItems); !errs.HasCode(err, "invalid_search_cursor") {
		t.Fatalf("expected invalid_search_cursor for mismatched scope, got %v", err)
	}
}

func TestRenderSearchSnippetDirectAndPinyin(t *testing.T) {
	direct := renderSearchSnippet("前言 共用词 结尾", "共用词", true)
	if direct.Text != "前言 共用词 结尾" || !slices.Equal(direct.Highlights, []searchquery.SearchHighlight{{Start: 3, End: 6}}) {
		t.Fatalf("unexpected direct snippet: %+v", direct)
	}
	original := renderSearchSnippet("见 ＳＴＯＲＹ-42 Payment API", "story-42 payment", true)
	if original.Text != "见 ＳＴＯＲＹ-42 Payment API" || !slices.Equal(original.Highlights, []searchquery.SearchHighlight{{Start: 2, End: 18}}) {
		t.Fatalf("unexpected original snippet: %+v", original)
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

type searchTimeoutStubDriver struct{}

func (searchTimeoutStubDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("use sql.OpenDB with searchTimeoutStubConnector")
}

type searchTimeoutStubConnector struct {
	queryErr      error
	sawTimeoutSet atomic.Bool
	sawSearchSQL  atomic.Bool
}

func (c *searchTimeoutStubConnector) Connect(context.Context) (driver.Conn, error) {
	return &searchTimeoutStubConn{state: c}, nil
}

func (c *searchTimeoutStubConnector) Driver() driver.Driver {
	return searchTimeoutStubDriver{}
}

type searchTimeoutStubConn struct {
	state *searchTimeoutStubConnector
}

func (c *searchTimeoutStubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *searchTimeoutStubConn) Close() error { return nil }

func (c *searchTimeoutStubConn) Begin() (driver.Tx, error) {
	return searchTimeoutStubTx{}, nil
}

func (c *searchTimeoutStubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return searchTimeoutStubTx{}, nil
}

func (c *searchTimeoutStubConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (c *searchTimeoutStubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "statement_timeout") {
		c.state.sawTimeoutSet.Store(true)
	}
	return driver.RowsAffected(0), nil
}

func (c *searchTimeoutStubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM tenant_members") {
		return &singleBoolRows{value: true}, nil
	}
	c.state.sawSearchSQL.Store(true)
	return nil, c.state.queryErr
}

type searchTimeoutStubTx struct{}

func (searchTimeoutStubTx) Commit() error   { return nil }
func (searchTimeoutStubTx) Rollback() error { return nil }

type singleBoolRows struct {
	value bool
	done  bool
}

func (r *singleBoolRows) Columns() []string { return []string{"exists"} }
func (r *singleBoolRows) Close() error      { return nil }
func (r *singleBoolRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.value
	return nil
}

func TestSearchTimeoutErrorConversion(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant-a", "member-1")
	if err != nil {
		t.Fatal(err)
	}
	caller := searchquery.MemberCaller(subject)
	const timeoutMessage = "搜索超时，请缩小搜索范围后重试"

	entries := []struct {
		name string
		call func(ctx context.Context, svc *Service) error
	}{
		{
			name: "global_search",
			call: func(ctx context.Context, svc *Service) error {
				_, err := svc.GlobalSearch(ctx, caller, searchquery.GlobalSearchInput{
					Query:      "接口",
					Categories: []string{SearchWorkItems},
					Limit:      5,
				})
				return err
			},
		},
		{
			name: "suggest_search",
			call: func(ctx context.Context, svc *Service) error {
				_, err := svc.SuggestSearch(ctx, caller, "接口")
				return err
			},
		},
	}

	cases := []struct {
		name         string
		queryErr     error
		wantStatus   int
		wantCode     string
		wantMessage  string
		wantInternal bool
	}{
		{
			name:         "context_deadline_exceeded",
			queryErr:     context.DeadlineExceeded,
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     errs.CodeSearchTimeout,
			wantMessage:  timeoutMessage,
			wantInternal: false,
		},
		{
			name:         "wrapped_deadline_exceeded",
			queryErr:     fmt.Errorf("search query: %w", context.DeadlineExceeded),
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     errs.CodeSearchTimeout,
			wantMessage:  timeoutMessage,
			wantInternal: false,
		},
		{
			name:         "pg_sqlstate_57014",
			queryErr:     &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"},
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     errs.CodeSearchTimeout,
			wantMessage:  timeoutMessage,
			wantInternal: false,
		},
		{
			name:         "wrapped_pg_sqlstate_57014",
			queryErr:     fmt.Errorf("search query: %w", &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}),
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     errs.CodeSearchTimeout,
			wantMessage:  timeoutMessage,
			wantInternal: false,
		},
		{
			name:         "context_canceled_preserved",
			queryErr:     context.Canceled,
			wantStatus:   http.StatusServiceUnavailable,
			wantCode:     errs.CodeCancelled,
			wantInternal: false,
		},
		{
			name:         "ordinary_db_error_masked",
			queryErr:     &pgconn.PgError{Code: "42P01", Message: "relation does not exist"},
			wantStatus:   http.StatusInternalServerError,
			wantCode:     errs.CodeInternal,
			wantInternal: true,
		},
	}

	for _, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					connector := &searchTimeoutStubConnector{queryErr: tc.queryErr}
					conn := sql.OpenDB(connector)
					t.Cleanup(func() { _ = conn.Close() })
					svc := NewService(platformdb.NewTxManager(conn))

					err := entry.call(t.Context(), svc)
					if err == nil {
						t.Fatal("expected error from search query, got nil")
					}
					if !connector.sawTimeoutSet.Load() {
						t.Fatal("expected SET LOCAL statement_timeout to execute before search query")
					}
					if !connector.sawSearchSQL.Load() {
						t.Fatal("expected injected error to be returned from search SQL execution")
					}

					mapped := httperr.MapHTTP(err)
					if mapped.Status != tc.wantStatus || mapped.Code != tc.wantCode || mapped.Internal != tc.wantInternal {
						t.Fatalf("MapHTTP(%v) = %+v, want status=%d code=%q internal=%t",
							err, mapped, tc.wantStatus, tc.wantCode, tc.wantInternal)
					}
					if tc.wantMessage != "" && mapped.Message != tc.wantMessage {
						t.Fatalf("MapHTTP(%v).Message = %q, want %q", err, mapped.Message, tc.wantMessage)
					}
					if mapped.Details != nil || mapped.WWWAuthenticate != "" {
						t.Fatalf("unexpected Details/WWWAuthenticate in mapped response: %+v", mapped)
					}
				})
			}
		})
	}
}
