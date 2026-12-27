package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/searchtext"
)

const globalSearchTimeout = 3 * time.Second

// Service executes read-only global search, suggestion, and recent item queries.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs a read-only search query service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

type globalSearchAccess struct {
	authorization authz.Context[sql.Tx]
	workItems     bool
	projects      bool
}

func (access globalSearchAccess) allowsCategory(category string) bool {
	if category == SearchProjects {
		return access.projects
	}
	return access.workItems
}

func invalidApplicationToken() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func applicationOperationForbidden() error {
	return errs.Forbidden(errs.CodeApplicationOperationDenied, "应用身份不能执行此操作")
}

func tenantMembershipRequired() error {
	return errs.Forbidden(errs.CodeTenantMembershipRequired, "需要组织成员权限")
}

func searchTenantContext(tx *sql.Tx, caller searchquery.Caller, permissionID string) (authz.Context[sql.Tx], error) {
	subject := caller.Subject
	if subject.Kind() == 0 {
		if caller.InstallationTokenDigest != [32]byte{} {
			return authz.Context[sql.Tx]{}, invalidApplicationToken()
		}
		return authz.Context[sql.Tx]{}, tenantMembershipRequired()
	}
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		if subject.Kind() == authz.Installation {
			return authz.Context[sql.Tx]{}, invalidApplicationToken()
		}
		return authz.Context[sql.Tx]{}, tenantMembershipRequired()
	}
	return scope, err
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active')
	)`, subject.TenantID(), subject.MemberID()).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return tenantMembershipRequired()
	}
	return nil
}

func liveApplicationScopes(ctx context.Context, tx *sql.Tx, caller searchquery.Caller) ([]string, error) {
	subject := caller.Subject
	if subject.Kind() != authz.Installation || subject.TenantID() == "" || subject.ApplicationID() == "" ||
		subject.InstallationID() == "" || caller.InstallationTokenDigest == [32]byte{} {
		return nil, invalidApplicationToken()
	}
	var rawScopes []byte
	err := tx.QueryRowContext(ctx, `SELECT array_to_json(t.scopes)
		FROM application_access_tokens t
		JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
		JOIN applications a ON a.id = i.application_id
		WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
		AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		caller.InstallationTokenDigest[:], subject.TenantID(), subject.InstallationID(), subject.ApplicationID()).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalidApplicationToken()
	}
	if err != nil {
		return nil, err
	}
	var scopes []string
	if err := json.Unmarshal(rawScopes, &scopes); err != nil {
		return nil, err
	}
	return scopes, nil
}

func loadGlobalSearchAccess(ctx context.Context, tx *sql.Tx, caller searchquery.Caller, permissionID string) (globalSearchAccess, error) {
	scope, err := searchTenantContext(tx, caller, permissionID)
	if err != nil {
		return globalSearchAccess{}, err
	}
	if scope.Subject().Kind() == authz.Member {
		if err := requireTenantMember(ctx, scope.Transaction(), scope.Subject()); err != nil {
			return globalSearchAccess{}, err
		}
		return globalSearchAccess{authorization: scope, workItems: true, projects: true}, nil
	}
	scopes, err := liveApplicationScopes(ctx, scope.Transaction(), caller)
	if err != nil {
		return globalSearchAccess{}, err
	}
	projectScope, workItemScope := scope.Permission().SearchInstallationScopes()
	return globalSearchAccess{
		authorization: scope,
		workItems:     slices.Contains(scopes, workItemScope),
		projects:      slices.Contains(scopes, projectScope),
	}, nil
}

// GlobalSearch runs a cross-category search inside a single REPEATABLE READ snapshot.
func (s *Service) GlobalSearch(ctx context.Context, caller searchquery.Caller, input searchquery.GlobalSearchInput) (searchquery.GlobalSearchResult, error) {
	return s.search(ctx, caller, input, false)
}

// SuggestSearch returns title-only suggestions (or recent items for blank member queries).
func (s *Service) SuggestSearch(ctx context.Context, caller searchquery.Caller, query string) (searchquery.GlobalSearchResult, error) {
	return s.search(ctx, caller, searchquery.GlobalSearchInput{Query: query, Limit: searchSuggestLimit, MatchScopes: []string{"title"}}, true)
}

// RecentSearchItems returns the calling member's recently accessed visible resources.
func (s *Service) RecentSearchItems(ctx context.Context, caller searchquery.Caller) ([]searchquery.RecentSearchItem, error) {
	if s == nil || s.tx == nil {
		return nil, platformdb.ErrNilDB
	}
	if caller.Subject.Kind() == authz.Installation || caller.InstallationTokenDigest != [32]byte{} {
		return nil, applicationOperationForbidden()
	}
	var items []searchquery.RecentSearchItem
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := searchTenantContext(tx, caller, recentItemReadPermission)
		if err != nil {
			return err
		}
		if err := requireTenantMember(ctx, scope.Transaction(), scope.Subject()); err != nil {
			return err
		}
		items, err = readRecentSearchItems(ctx, scope)
		return err
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Service) search(ctx context.Context, caller searchquery.Caller, input searchquery.GlobalSearchInput, suggest bool) (result searchquery.GlobalSearchResult, err error) {
	if s == nil || s.tx == nil {
		return searchquery.GlobalSearchResult{}, platformdb.ErrNilDB
	}
	if err := normalizeGlobalSearchInput(&input, suggest); err != nil {
		return searchquery.GlobalSearchResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, globalSearchTimeout)
	defer cancel()
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errs.New(http.StatusServiceUnavailable, errs.CodeSearchTimeout, "搜索超时，请缩小搜索范围后重试")
			return
		}
		if code, ok := platformdb.SQLState(err); ok && code == "57014" {
			err = errs.New(http.StatusServiceUnavailable, errs.CodeSearchTimeout, "搜索超时，请缩小搜索范围后重试")
		}
	}()
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '2500ms'`); err != nil {
			return err
		}
		permissionID := globalSearchQueryPermission
		if suggest {
			permissionID = globalSearchSuggestPermission
		}
		access, err := loadGlobalSearchAccess(ctx, tx, caller, permissionID)
		if err != nil {
			return err
		}
		result.Groups = []searchquery.SearchGroup{}
		if input.Query == "" && access.authorization.Subject().Kind() == authz.Member {
			// Continue in the already-authorized member snapshot for the recent provider.
			recentScope, err := authz.NewTenantContext(access.authorization.Transaction(), access.authorization.Subject(),
				access.authorization.TenantID(), recentItemReadPermission)
			if err != nil {
				return err
			}
			items, err := readRecentSearchItems(ctx, recentScope)
			if err != nil {
				return err
			}
			result.RecentItems = &items
			return nil
		}
		authorizedCategory := false
		for _, category := range input.Categories {
			if !access.allowsCategory(category) {
				continue
			}
			authorizedCategory = true
			if input.Query == "" {
				continue
			}
			group, err := searchCategoryGroup(ctx, access, input, category, suggest)
			if err != nil {
				return err
			}
			result.Groups = append(result.Groups, group)
		}
		if !authorizedCategory {
			return errs.Forbidden(errs.CodeInsufficientScope, "应用访问令牌未获得此权限")
		}
		return nil
	})
	if err != nil {
		return searchquery.GlobalSearchResult{}, err
	}
	return result, nil
}

type searchPageRow struct {
	searchquery.SearchItem
	Score int
	// Source is the stored text of the matching description or comment, which
	// is Markdown when Rich is set. Without it, the title matched.
	Source             *string
	Rich               bool
	FileNames          string
	Direct             bool
	TitleMatched       bool
	DescriptionMatched bool
	CommentMatched     bool
}

type searchMatchMode uint8

const (
	matchLen1 searchMatchMode = iota
	matchLen2
	matchContains
	matchContainsPinyin
)

type searchPlannerSettings struct {
	planCacheMode string
	jit           string
}

// Custom plans account for each query pattern and authorized project set.
// Work-item visibility has many predicates, so LLVM compilation can cost more
// than evaluating them. Capture the original settings for other categories.
func tuneWorkItemSearchPlanner(ctx context.Context, tx *sql.Tx) (searchPlannerSettings, error) {
	var previous searchPlannerSettings
	var customPlan, jitOff string
	err := tx.QueryRowContext(ctx, `WITH previous AS MATERIALIZED (
		SELECT current_setting('plan_cache_mode') AS plan_cache_mode, current_setting('jit') AS jit
	)
	SELECT previous.plan_cache_mode, previous.jit,
		set_config('plan_cache_mode','force_custom_plan',true), set_config('jit','off',true)
	FROM previous`).Scan(&previous.planCacheMode, &previous.jit, &customPlan, &jitOff)
	return previous, err
}

func (settings searchPlannerSettings) restore(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT set_config('plan_cache_mode',$1,true), set_config('jit',$2,true)`,
		settings.planCacheMode, settings.jit)
	return err
}

func resolveSearchMatchMode(query string, queryLength int, includeTitle bool) (searchMatchMode, string) {
	switch queryLength {
	case 1:
		return matchLen1, ""
	case 2:
		return matchLen2, ""
	default:
		if includeTitle {
			if pinyin := searchPinyinQuery(query); pinyin != "" {
				return matchContainsPinyin, pinyin
			}
		}
		return matchContains, ""
	}
}

func searchCategoryGroup(ctx context.Context, access globalSearchAccess, input searchquery.GlobalSearchInput, category string, suggest bool) (searchquery.SearchGroup, error) {
	group := searchquery.SearchGroup{Category: category, Items: []searchquery.SearchItem{}}
	if !suggest {
		group.Total = new(int)
	}
	subject := access.authorization.Subject()
	application := subject.Kind() == authz.Installation
	scope, err := searchCursorScope(subject, input, category)
	if err != nil {
		return group, err
	}
	position, err := decodeSearchPosition(input.Cursors[category], scope, category)
	if err != nil {
		return group, err
	}
	if category == SearchViews && application {
		return group, nil
	}
	workItems := category == SearchWorkItems
	queryLength := utf8.RuneCountInString(input.Query)
	workItemContains := workItems && queryLength >= 3
	if !workItemContains && !slices.Contains(input.MatchScopes, "title") {
		return group, nil
	}
	titleOnly := !workItemContains || (len(input.MatchScopes) == 1 && input.MatchScopes[0] == "title")
	mode, pinyin := resolveSearchMatchMode(input.Query, queryLength, slices.Contains(input.MatchScopes, "title"))
	tx := access.authorization.Transaction()

	var total int
	var rows []searchPageRow
	if workItems {
		var projectIDs []string
		var settings searchPlannerSettings
		if workItemContains {
			projectIDs, err = workItemProjectIDs(ctx, tx, subject, application, input.ProjectIDs, input.SpaceIDs)
			if err != nil || len(projectIDs) == 0 {
				return group, err
			}
			settings, err = tuneWorkItemSearchPlanner(ctx, tx)
			if err != nil {
				return group, err
			}
		}
		total, rows, err = execWorkItemSearch(ctx, tx, subject, application, input, position, mode, pinyin, projectIDs, titleOnly, suggest)
		if err != nil {
			return group, err
		}
		if workItemContains && len(input.Categories) > 1 {
			if err := settings.restore(ctx, tx); err != nil {
				return group, err
			}
		}
	} else {
		var raw []byte
		total, raw, err = execCatalogSearch(ctx, tx, subject, application, category, input, position, mode, pinyin, suggest)
		if err != nil {
			return group, err
		}
		if err := json.Unmarshal(raw, &rows); err != nil {
			return group, err
		}
	}
	if !suggest {
		*group.Total = min(total, searchTotalCap)
		group.TotalIsLowerBound = total > searchTotalCap
		if len(rows) > input.Limit {
			last := rows[input.Limit-1]
			group.NextCursor, err = encodeSearchPosition(searchPosition{
				Scope: scope, Score: last.Score, UpdatedAt: last.UpdatedAt, Kind: last.Kind, ProjectID: last.ProjectID, ID: last.ID,
			})
			if err != nil {
				return group, err
			}
			rows = rows[:input.Limit]
		}
	}
	for _, row := range rows {
		item := row.SearchItem
		if row.TitleMatched {
			item.MatchedScopes = append(item.MatchedScopes, "title")
		}
		if row.DescriptionMatched {
			item.MatchedScopes = append(item.MatchedScopes, "description")
		}
		if row.CommentMatched {
			item.MatchedScopes = append(item.MatchedScopes, "comment")
		}
		source := item.Title
		if row.Source != nil {
			source = *row.Source
		}
		readable, err := searchtext.Readable(source, row.Rich)
		if err != nil {
			return group, err
		}
		if row.FileNames != "" {
			readable = strings.TrimPrefix(readable+"\n"+row.FileNames, "\n")
		}
		item.Snippet = renderSearchSnippet(readable, input.Query, row.Direct)
		item.APIPath = item.ResourceAPIPath(application)
		group.Items = append(group.Items, item)
	}
	return group, nil
}

func optionalTextArray(values []string) any {
	if len(values) == 0 {
		return nil
	}
	return values
}

func optionalTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}
