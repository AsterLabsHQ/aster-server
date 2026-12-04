package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/authz"
)

const globalSearchTimeout = 3 * time.Second

type globalSearchAccess struct {
	authorization authz.Context
	workItems     bool
	projects      bool
}

func searchTenantContext(tx *sql.Tx, actor Principal, permissionID string) (authz.Context, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		if actor.IsApplication() {
			return authz.Context{}, invalidApplicationToken()
		}
		return authz.Context{}, tenantMembershipRequired()
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context{}, applicationOperationForbidden()
	}
	return scope, err
}

func loadGlobalSearchAccess(ctx context.Context, tx *sql.Tx, actor Principal, permissionID string) (globalSearchAccess, error) {
	scope, err := searchTenantContext(tx, actor, permissionID)
	if err != nil {
		return globalSearchAccess{}, err
	}
	if scope.Subject().Kind() == authz.Member {
		if err := requireTenantMember(ctx, scope.Transaction(), actor); err != nil {
			return globalSearchAccess{}, err
		}
		return globalSearchAccess{authorization: scope, workItems: true, projects: true}, nil
	}
	identity, err := liveApplicationIdentityForActor(ctx, scope.Transaction(), actor)
	if err != nil {
		return globalSearchAccess{}, err
	}
	projectScope, workItemScope := scope.Permission().SearchInstallationScopes()
	return globalSearchAccess{
		authorization: scope,
		workItems:     slices.Contains(identity.Scopes, workItemScope),
		projects:      slices.Contains(identity.Scopes, projectScope),
	}, nil
}

func (access globalSearchAccess) allowsCategory(category string) bool {
	if category == SearchProjects {
		return access.projects
	}
	return access.workItems
}

func (s *Store) GlobalSearch(ctx context.Context, actor Principal, input GlobalSearchInput) (GlobalSearchResult, error) {
	return s.search(ctx, actor, input, false)
}

func (s *Store) SuggestSearch(ctx context.Context, actor Principal, query string) (GlobalSearchResult, error) {
	return s.search(ctx, actor, GlobalSearchInput{Query: query, Limit: searchSuggestLimit, MatchScopes: []string{"title"}}, true)
}

func (s *Store) search(ctx context.Context, actor Principal, input GlobalSearchInput, suggest bool) (result GlobalSearchResult, err error) {
	if err := normalizeGlobalSearchInput(&input, suggest); err != nil {
		return GlobalSearchResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, globalSearchTimeout)
	defer cancel()
	defer func() {
		var postgres *pgconn.PgError
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &postgres) && postgres.Code == "57014") {
			err = &Error{Code: "search_timeout", Message: "搜索超时，请缩小搜索范围后重试", Status: 503}
		}
	}()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return GlobalSearchResult{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '2500ms'`); err != nil {
		return GlobalSearchResult{}, err
	}
	permissionID := "global_search.query"
	if suggest {
		permissionID = "global_search.suggest"
	}
	access, err := loadGlobalSearchAccess(ctx, tx, actor, permissionID)
	if err != nil {
		return GlobalSearchResult{}, err
	}
	result.Groups = []SearchGroup{}
	if input.Query == "" && access.authorization.Subject().Kind() == authz.Member {
		// Continue in the already-authorized member snapshot for the recent provider.
		recentScope, err := authz.NewTenantContext(access.authorization.Transaction(), access.authorization.Subject(),
			access.authorization.TenantID(), recentItemReadPermission)
		if err != nil {
			return GlobalSearchResult{}, err
		}
		items, err := readRecentSearchItems(ctx, recentScope)
		if err != nil {
			return GlobalSearchResult{}, err
		}
		result.RecentItems = &items
		return result, tx.Commit()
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
			return GlobalSearchResult{}, err
		}
		result.Groups = append(result.Groups, group)
	}
	if !authorizedCategory {
		return GlobalSearchResult{}, &Error{Code: "insufficient_scope", Message: "应用访问令牌未获得此权限", Status: 403}
	}
	return result, tx.Commit()
}

type globalSearchSQL struct {
	input       GlobalSearchInput
	application bool
	titleOnly   bool
	tenant      string
	member      string
	args        []any
}

func (q *globalSearchSQL) bind(value any) string {
	q.args = append(q.args, value)
	return "$" + strconv.Itoa(len(q.args))
}

func (q *globalSearchSQL) dateFilter(created, updated string) string {
	var filter strings.Builder
	for _, bound := range []struct {
		column, comparison string
		value              *time.Time
	}{
		{created, ">=", q.input.CreatedFrom}, {created, "<=", q.input.CreatedTo},
		{updated, ">=", q.input.UpdatedFrom}, {updated, "<=", q.input.UpdatedTo},
	} {
		if bound.column != "" && bound.value != nil {
			filter.WriteString(" AND " + bound.column + bound.comparison + q.bind(*bound.value) + "::timestamptz")
		}
	}
	return filter.String()
}

func (q *globalSearchSQL) projectScopes(installationID string) string {
	base := `SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
		FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
		WHERE member.tenant_id=` + q.tenant + ` AND member.member_id=` + q.member
	if q.application {
		base = `SELECT p.tenant_id,p.id,p.space_id,false AS admin
			FROM application_project_grants grant_row JOIN active_projects p ON (p.tenant_id,p.id)=(grant_row.tenant_id,grant_row.project_id)
			WHERE grant_row.tenant_id=` + q.tenant + ` AND grant_row.installation_id=` + q.bind(installationID)
	}
	var filter strings.Builder
	if len(q.input.ProjectIDs) != 0 {
		filter.WriteString(" AND id=ANY(" + q.bind(q.input.ProjectIDs) + "::text[])")
	}
	if len(q.input.SpaceIDs) != 0 {
		filter.WriteString(" AND space_id=ANY(" + q.bind(q.input.SpaceIDs) + "::text[])")
	}
	return `search_authorized_projects AS NOT MATERIALIZED (` + base + `),
		search_projects AS NOT MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true` + filter.String() + `)`
}

var searchLikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func (q *globalSearchSQL) matchedFragments(category string, queryLength int, projectIDs []string) string {
	parts := q.input.Query
	kind := "sd.object_kind='work_item'"
	switch category {
	case SearchProjects:
		kind = "sd.object_kind='project'"
	case SearchViews:
		kind = "sd.object_kind='view'"
	case SearchCharts:
		kind = "sd.object_kind IN ('chart','dashboard')"
	}
	key := `sd.tenant_id=` + q.tenant + ` AND ` + kind
	if category != SearchWorkItems {
		key += " AND sd.object_kind<>'work_item'"
	}
	if queryLength < 3 {
		literal := q.bind(parts)
		matches := `sd.fragment_kind='title' AND left(sd.content,2)=` + literal
		if queryLength == 1 {
			prefix := q.bind(searchLikeEscaper.Replace(parts) + "%")
			matches = `sd.fragment_kind='title' AND left(sd.content,2) LIKE ` + prefix + ` ESCAPE '!'`
		}
		join, projectScope := "JOIN", ""
		if category == SearchCharts || category == SearchViews {
			join, projectScope = "LEFT JOIN", "(sd.project_id IS NULL OR p.id IS NOT NULL) AND "
		}
		return `matched_search_fragments AS (
			SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
				CASE WHEN sd.content=` + literal + ` THEN 5 ELSE 4 END AS score,true AS direct
			FROM search_documents sd ` + join + ` search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
			WHERE ` + projectScope + key + ` AND ` + matches + `)`
	}
	if len(projectIDs) != 0 {
		key += " AND sd.project_id=ANY(" + q.bind(projectIDs) + "::text[])"
	}
	exact := q.bind(parts)
	prefix := q.bind(searchLikeEscaper.Replace(parts) + "%")
	contains := q.bind("%" + searchLikeEscaper.Replace(parts) + "%")
	scopes := "sd.fragment_kind='title'"
	if !q.titleOnly {
		scopes = "sd.fragment_kind=ANY(" + q.bind(q.input.MatchScopes) + "::text[])"
	}
	pinyinMatch := "false"
	if pinyin := searchPinyinQuery(parts); pinyin != "" && slices.Contains(q.input.MatchScopes, "title") {
		pattern := q.bind("%" + pinyin + "%")
		pinyinMatch = "(sd.fragment_kind='title' AND (sd.pinyin LIKE " + pattern + " OR sd.initials LIKE " + pattern + "))"
	}
	contentMatch := `sd.content LIKE ` + contains + ` ESCAPE '!'`
	return `matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=` + exact + ` THEN 5
				WHEN sd.content LIKE ` + prefix + ` ESCAPE '!' THEN 4 WHEN ` + contentMatch + ` THEN 3 ELSE 2 END AS score,
			(` + contentMatch + `) AS direct
		FROM search_documents sd WHERE ` + key + ` AND ` + scopes + `
			AND ((` + contentMatch + `) OR ` + pinyinMatch + `))`
}

func searchPinyinQuery(query string) string {
	if strings.ContainsFunc(query, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ')
	}) {
		return ""
	}
	compressed := strings.ReplaceAll(query, " ", "")
	// Short contains patterns have no usable trigrams even when the input
	// contains enough characters before spaces are removed.
	if len(compressed) < 3 {
		return ""
	}
	return compressed
}

type searchPageRow struct {
	SearchItem
	Score              int
	Content            string
	Direct             bool
	TitleMatched       bool
	DescriptionMatched bool
	CommentMatched     bool
}

func searchCategoryGroup(ctx context.Context, access globalSearchAccess, input GlobalSearchInput, category string, suggest bool,
) (SearchGroup, error) {
	group := SearchGroup{Category: category, Items: []SearchItem{}}
	if !suggest {
		group.Total = new(int)
	}
	subject := access.authorization.Subject()
	application := subject.Kind() == authz.Installation
	scope, err := searchCursorScope(subject, input, category)
	if err != nil {
		return group, err
	}
	position, err := decodeSearchPosition(input.Cursors[category], scope)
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
	query := globalSearchSQL{input: input, application: application, titleOnly: titleOnly}
	query.tenant = query.bind(access.authorization.TenantID())
	query.member = "''::text"
	if !application {
		query.member = query.bind(subject.MemberID())
	}
	scopes := query.projectScopes(subject.InstallationID())
	tx := access.authorization.Transaction()
	var projectIDs []string
	var settings searchPlannerSettings
	if workItemContains {
		projectIDs, err = query.workItemProjectIDs(ctx, tx, scopes)
		if err != nil || len(projectIDs) == 0 {
			return group, err
		}
		settings, err = tuneWorkItemSearchPlanner(ctx, tx)
		if err != nil {
			return group, err
		}
	}
	var visible string
	if workItems {
		visible = query.workItemRows()
	} else {
		visible = query.catalogRows(category)
	}
	fragments := query.matchedFragments(category, queryLength, projectIDs)
	statement := query.pageStatement(scopes, fragments, visible, position, workItems, suggest)
	var total int
	var raw []byte
	if err := tx.QueryRowContext(ctx, statement, query.args...).Scan(&total, &raw); err != nil {
		return group, err
	}
	if workItemContains {
		if err := settings.restore(ctx, tx); err != nil {
			return group, err
		}
	}
	var rows []searchPageRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return group, err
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
		item.Snippet = renderSearchSnippet(row.Content, input.Query, row.Direct)
		item.APIPath = item.resourceAPIPath(application)
		group.Items = append(group.Items, item)
	}
	return group, nil
}

const searchPageOrder = `score DESC,visible_updated_at DESC,object_kind COLLATE "C" DESC,project_id COLLATE "C" DESC,object_id COLLATE "C" DESC`
const searchPageColumns = `project_id,object_kind,object_id`

func (q *globalSearchSQL) pageStatement(scopes, fragments, visible string, position searchPosition, workItems, suggest bool) string {
	cursor := ""
	if position.Score != 0 {
		cursor = `WHERE (score,visible_updated_at,object_kind COLLATE "C",project_id COLLATE "C",object_id COLLATE "C") < (` +
			q.bind(position.Score) + `::int,` + q.bind(position.UpdatedAt) + `::timestamptz,` +
			q.bind(position.Kind) + `::text,` + q.bind(position.ProjectID) + `::text,` + q.bind(position.ID) + `::text)`
	}
	limit := q.input.Limit
	count := "0"
	if !suggest {
		limit++
		count = `(SELECT count(*)::int FROM (SELECT 1 FROM search_timed_objects LIMIT ` + strconv.Itoa(searchTotalCap+1) + `) visible_total)`
	}
	objects := `SELECT DISTINCT ON (` + searchPageColumns + `) fragment.*,
			bool_or(fragment_kind='title') OVER object_key AS title_matched,
			bool_or(fragment_kind='description') OVER object_key AS description_matched,
			bool_or(fragment_kind='comment') OVER object_key AS comment_matched
		FROM visible_search_fragments fragment
		WINDOW object_key AS (PARTITION BY ` + searchPageColumns + `)
		ORDER BY ` + searchPageColumns + `,score DESC, fragment_kind COLLATE "C",fragment_id COLLATE "C"`
	if q.titleOnly {
		// The search document key guarantees one title per visible object.
		objects = `SELECT fragment.*,true AS title_matched,false AS description_matched,false AS comment_matched
			FROM visible_search_fragments fragment`
	}
	updatedAt, timeJoin, updatedFilter := "item.updated_at", "", ""
	if workItems {
		updatedAt, timeJoin = q.workItemSearchTimestamp("item")
		updatedFilter = q.dateFilter("", updatedAt)
	}
	// A separate probe for space-owned documents allows both branches to use
	// the complete unique key, including its nullable project component.
	documentKey := `(document.tenant_id,document.object_kind,document.object_id,document.fragment_kind,document.fragment_id)
		=(` + q.tenant + `,page.object_kind,page.object_id,page.fragment_kind,page.fragment_id)`
	return `WITH ` + scopes + `,` + fragments + `,
		visible_search_fragments(object_kind,object_id,project_id,space_id,owner_kind,owner_id,title,type_id,status,status_category,
			archived,created_at,updated_at,fragment_kind,fragment_id,score,direct,document_project_id) AS (` + visible + `),
		search_objects AS (` + objects + `),
		search_timed_objects AS (
			SELECT item.*,` + updatedAt + ` AS visible_updated_at FROM search_objects item` + timeJoin + `
			WHERE true` + updatedFilter + `
		),
		search_page AS (SELECT * FROM search_timed_objects ` + cursor + ` ORDER BY ` + searchPageOrder + `
			LIMIT ` + q.bind(limit) + `::int)
		SELECT ` + count + `,
			COALESCE(jsonb_agg(jsonb_build_object(
				'kind',page.object_kind,'id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
				'ownerKind',page.owner_kind,'ownerId',page.owner_id,'title',page.title,'typeId',page.type_id,'status',page.status,
				'statusCategory',page.status_category,'archived',page.archived,'createdAt',page.created_at,'updatedAt',page.visible_updated_at,
				'score',page.score,'direct',page.direct,'content',document.content,
				'titleMatched',page.title_matched,'descriptionMatched',page.description_matched,'commentMatched',page.comment_matched
			) ORDER BY page.score DESC,page.visible_updated_at DESC,page.object_kind COLLATE "C" DESC,
				page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
		FROM search_page page
		JOIN LATERAL (
			SELECT document.content FROM search_documents document
			WHERE ` + documentKey + ` AND document.project_id=page.document_project_id
			UNION ALL
			SELECT document.content FROM search_documents document
			WHERE ` + documentKey + ` AND page.document_project_id='' AND document.project_id IS NULL
		) document ON true`
}

func renderSearchSnippet(content, query string, direct bool) SearchSnippet {
	const snippetLength = 160
	snippet := SearchSnippet{Highlights: []SearchHighlight{}}
	runes := []rune(content)
	start, end := 0, 0
	if direct {
		if index := strings.Index(content, query); index >= 0 {
			start = utf8.RuneCountInString(content[:index])
			end = start + utf8.RuneCountInString(query)
		}
	} else if phonetic := searchPinyinQuery(query); phonetic != "" {
		full, initials := searchTitlePhonetics(content, true)
		for _, text := range []searchPhoneticText{full, initials} {
			if index := strings.Index(text.value, phonetic); index >= 0 {
				offset := utf8.RuneCountInString(text.value[:index])
				start, end = text.positions[offset], text.positions[offset+len(phonetic)-1]+1
				break
			}
		}
	}
	window := max(0, start-snippetLength/4)
	snippet.Text = string(runes[window:min(len(runes), window+max(snippetLength, end-window))])
	if start < end {
		snippet.Highlights = append(snippet.Highlights, SearchHighlight{Start: start - window, End: end - window})
	}
	return snippet
}
