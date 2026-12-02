package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type workItemProjectScope struct {
	ids    []string
	spaces []string
	admins []bool
}

type workItemSearchTier int

const (
	workItemTierShortTitle workItemSearchTier = iota
	workItemTierTitlePrefix
	workItemTierTitleContains
	workItemTierTitlePinyin
	workItemTierBody
)

func loadWorkItemSearchProjects(ctx context.Context, tx *sql.Tx, actor Principal, access globalSearchAccess, input GlobalSearchInput) (workItemProjectScope, error) {
	q := globalSearchSQL{input: input, application: access.application}
	q.tenant = q.bind(actor.TenantID)
	var base string
	if access.application {
		base = `SELECT p.id,p.space_id,false AS admin
			FROM application_project_grants grant_row JOIN active_projects p ON (p.tenant_id,p.id)=(grant_row.tenant_id,grant_row.project_id)
			WHERE grant_row.tenant_id=` + q.tenant + ` AND grant_row.installation_id=` + q.bind(access.installation)
	} else {
		base = `SELECT p.id,p.space_id,member.role='admin' AS admin
			FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
			WHERE member.tenant_id=` + q.tenant + ` AND member.member_id=` + q.bind(access.member)
	}
	var filter strings.Builder
	if len(input.ProjectIDs) != 0 {
		filter.WriteString(" AND p.id=ANY(" + q.bind(input.ProjectIDs) + "::text[])")
	}
	if len(input.SpaceIDs) != 0 {
		filter.WriteString(" AND p.space_id=ANY(" + q.bind(input.SpaceIDs) + "::text[])")
	}
	rows, err := tx.QueryContext(ctx, base+filter.String(), q.args...)
	if err != nil {
		return workItemProjectScope{}, err
	}
	defer rows.Close()
	var scope workItemProjectScope
	for rows.Next() {
		var id, spaceID string
		var admin bool
		if err := rows.Scan(&id, &spaceID, &admin); err != nil {
			return workItemProjectScope{}, err
		}
		scope.ids = append(scope.ids, id)
		scope.spaces = append(scope.spaces, spaceID)
		scope.admins = append(scope.admins, admin)
	}
	return scope, rows.Err()
}

func searchWorkItemsGroup(
	ctx context.Context, tx *sql.Tx, actor Principal, access globalSearchAccess,
	input GlobalSearchInput, cursorScope string, position searchPosition, suggest bool,
) (SearchGroup, error) {
	group := SearchGroup{Category: SearchWorkItems, Items: []SearchItem{}}
	if !suggest {
		group.Total = new(int)
	}
	// Parameterized LIKE patterns on search_documents (both pg_trgm contains and
	// text_pattern_ops prefix) lose index selectivity when PostgreSQL switches a
	// pgx-cached prepared statement to a generic plan on its 6th execution. Scope
	// force_custom_plan strictly to work_items so catalog categories keep cached
	// plans and avoid ~23 ms of repeated multi-branch query planning overhead. Also
	// disable JIT for work-item search queries, whose visibility subplans contain
	// ~180 expressions that cost 800-1300 ms to LLVM-compile when only tens of rows
	// are evaluated.
	if _, err := tx.ExecContext(ctx, `SELECT set_config('plan_cache_mode', 'force_custom_plan', true), set_config('jit', 'off', true)`); err != nil {
		return group, err
	}
	defer func() {
		_, _ = tx.ExecContext(ctx, `SELECT set_config('plan_cache_mode', 'auto', true)`)
	}()

	projects, err := loadWorkItemSearchProjects(ctx, tx, actor, access, input)
	if err != nil {
		return group, err
	}
	if len(projects.ids) == 0 {
		return group, nil
	}

	runeLen := utf8.RuneCountInString(input.Query)
	hasTitle := slices.Contains(input.MatchScopes, "title")
	hasDesc := runeLen >= 3 && slices.Contains(input.MatchScopes, "description")
	hasComment := runeLen >= 3 && !access.application && slices.Contains(input.MatchScopes, "comment")
	pinyin := ""
	if runeLen >= 3 && hasTitle {
		pinyin = searchPinyinQuery(input.Query)
	}

	need := input.Limit
	if !suggest {
		need++
	}

	var tiers []workItemSearchTier
	if runeLen < 3 {
		tiers = []workItemSearchTier{workItemTierShortTitle}
	} else {
		if hasTitle && (position.Score == 0 || position.Score >= 4) {
			tiers = append(tiers, workItemTierTitlePrefix)
		}
		if hasTitle && (position.Score == 0 || position.Score >= 3) {
			tiers = append(tiers, workItemTierTitleContains)
		}
		if hasTitle && pinyin != "" && (position.Score == 0 || position.Score >= 2) {
			tiers = append(tiers, workItemTierTitlePinyin)
		}
		if hasDesc || hasComment {
			tiers = append(tiers, workItemTierBody)
		}
	}

	rows := make([]searchPageRow, 0, need)
	knownPrefixCount := -1
	knownContainsCount := -1
	knownPinyinCount := -1
	for _, tier := range tiers {
		if len(rows) >= need {
			break
		}
		remaining := need - len(rows)
		tierRows, err := queryWorkItemTierPage(
			ctx, tx, actor, access, input, projects, tier,
			runeLen, hasTitle, hasDesc, hasComment, pinyin, position, remaining,
		)
		if err != nil {
			return group, err
		}
		rows = append(rows, tierRows...)
		// On page 1 (no cursor), a tier that returned fewer rows than requested
		// was completely exhausted, so countWorkItemMatches can reuse its exact
		// visible count without re-scanning that partition.
		if position.Score == 0 && len(tierRows) < remaining {
			switch tier {
			case workItemTierShortTitle, workItemTierTitlePrefix:
				knownPrefixCount = len(tierRows)
			case workItemTierTitleContains:
				knownContainsCount = len(tierRows)
			case workItemTierTitlePinyin:
				knownPinyinCount = len(tierRows)
			}
		}
	}

	total := 0
	if !suggest {
		if position.Score == 0 && len(rows) < need {
			// On page 1 without a cursor, exhausting all active tiers with fewer than
			// limit+1 visible rows already yields the exact visible total.
			total = len(rows)
		} else {
			knownTitleOtherCount := -1
			if knownContainsCount >= 0 && (pinyin == "" || knownPinyinCount >= 0) {
				knownTitleOtherCount = knownContainsCount
				if knownPinyinCount > 0 {
					knownTitleOtherCount += knownPinyinCount
				}
			}
			total, err = countWorkItemMatches(
				ctx, tx, actor, access, input, projects,
				runeLen, hasTitle, hasDesc, hasComment, pinyin,
				knownPrefixCount, knownTitleOtherCount,
			)
			if err != nil {
				return group, err
			}
		}
	}
	return finalizeSearchGroup(group, rows, total, cursorScope, access.application, input, suggest)
}

func newWorkItemSQL(actor Principal, access globalSearchAccess, input GlobalSearchInput, projects workItemProjectScope) (globalSearchSQL, string, string) {
	q := globalSearchSQL{input: input, application: access.application}
	q.tenant = q.bind(actor.TenantID)
	q.member = "''::text"
	if !access.application {
		q.member = q.bind(access.member)
	}
	projectIDsArg := q.bind(projects.ids)
	spacesArg := q.bind(projects.spaces)
	adminsArg := q.bind(projects.admins)
	scopeCTE := `search_scope(project_id,space_id,admin) AS (
		SELECT * FROM unnest(` + projectIDsArg + `::text[],` + spacesArg + `::text[],` + adminsArg + `::bool[])
	)`
	return q, projectIDsArg, scopeCTE
}

func (q *globalSearchSQL) workItemCheapRecordFilters(alias string) string {
	const updatedExpr = "COALESCE("
	updatedAt := updatedExpr + alias + ".updated_at," + alias + ".created_at)"
	var b strings.Builder
	b.WriteString(alias + ".deleted_at IS NULL")
	if !q.input.IncludeArchived || q.application {
		b.WriteString(" AND " + alias + ".archived_at IS NULL")
	}
	b.WriteString(q.dateFilter(alias+".created_at", updatedAt))
	if len(q.input.TypeIDs) > 0 {
		b.WriteString(" AND " + alias + ".type_id=ANY(" + q.bind(q.input.TypeIDs) + "::text[])")
	}
	if len(q.input.CreatorIDs) > 0 {
		b.WriteString(" AND " + alias + ".created_by_member_id=ANY(" + q.bind(q.input.CreatorIDs) + "::text[])")
	}
	return b.String()
}

func (q *globalSearchSQL) workItemVisibilityJoinsAndWhere(adminExpr string) (string, string) {
	joins := `LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
			=(r.tenant_id,r.project_id,r.type_id)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN LATERAL (
			SELECT status.item->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
			WHERE status.item->>'id'=r.status
			LIMIT 1
		) matching_status ON true`
	var where strings.Builder
	where.WriteString("(" + adminExpr + " OR (visible_type.id IS NOT NULL AND " + recordTypeVisibilitySQL("r", "visible_type", q.member) + "))")
	if !q.input.IncludeCompleted {
		where.WriteString(" AND matching_status.category IS DISTINCT FROM 'done'")
	}
	if len(q.input.ParticipantIDs) > 0 {
		where.WriteString(` AND EXISTS (
			SELECT 1 FROM unnest(` + q.bind(q.input.ParticipantIDs) + `::text[]) AS participant(member_id)
			WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
		)`)
	}
	return joins, where.String()
}

func (q *globalSearchSQL) workItemExactTitleExpr(alias string, runeLen int, exactArg string) string {
	if runeLen < 200 {
		return "left(" + alias + ".content,200)=" + exactArg
	}
	return "(left(" + alias + ".content,200)=" + exactArg + " AND " + alias + ".content=" + exactArg + ")"
}

func (q *globalSearchSQL) workItemTitleAnyMatchPredicate(alias, containsArg, pinyin string) string {
	pred := alias + ".content LIKE " + containsArg + " ESCAPE '!'"
	if pinyin != "" {
		pattern := q.bind("%" + pinyin + "%")
		pred = "(" + pred + " OR " + alias + ".pinyin LIKE " + pattern + " OR " + alias + ".initials LIKE " + pattern + ")"
	}
	return pred
}

func (q *globalSearchSQL) workItemBodyFragmentReadable(recordAlias, fragKindExpr, fragIDExpr, adminExpr string, hasDesc, hasComment bool) string {
	var parts []string
	if hasDesc {
		parts = append(parts, `(`+fragKindExpr+`='description' AND EXISTS (
			SELECT 1 FROM field_defs field
			WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(`+recordAlias+`.tenant_id,`+recordAlias+`.project_id,`+recordAlias+`.type_id,`+fragIDExpr+`)
				AND field.kind IN `+recordSearchTextFieldKinds+` AND jsonb_typeof(`+recordAlias+`.attributes->field.id)='string'
				AND `+recordFieldReadableSQL(recordAlias, "field", q.member, adminExpr)+`
		))`)
	}
	if hasComment {
		parts = append(parts, `(`+fragKindExpr+`='comment' AND EXISTS (
			SELECT 1 FROM record_comments comment
			WHERE (comment.tenant_id,comment.project_id,comment.record_id)=(`+recordAlias+`.tenant_id,`+recordAlias+`.project_id,`+recordAlias+`.id)
				AND comment.id=CASE WHEN `+fragKindExpr+`='comment' AND pg_input_is_valid(`+fragIDExpr+`,'uuid')
					THEN `+fragIDExpr+`::uuid END
				AND comment.deleted_at IS NULL
		))`)
	}
	if len(parts) == 0 {
		return "false"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func queryWorkItemTierPage(
	ctx context.Context, tx *sql.Tx, actor Principal, access globalSearchAccess,
	input GlobalSearchInput, projects workItemProjectScope, tier workItemSearchTier,
	runeLen int, hasTitle, hasDesc, hasComment bool, pinyin string, position searchPosition, limit int,
) ([]searchPageRow, error) {
	q, projectIDsArg, scopeCTE := newWorkItemSQL(actor, access, input, projects)
	parts := input.Query

	var tierWhere, scoreExpr, directExpr string
	var containsArg string
	if hasDesc || hasComment || tier == workItemTierTitleContains || tier == workItemTierTitlePinyin {
		containsArg = q.bind("%" + searchLikeEscaper.Replace(parts) + "%")
	}

	switch tier {
	case workItemTierShortTitle, workItemTierTitlePrefix:
		exactArg := q.bind(parts)
		prefixArg := q.bind(searchLikeEscaper.Replace(parts) + "%")
		exactExpr := q.workItemExactTitleExpr("sd", runeLen, exactArg)
		tierWhere = "sd.fragment_kind='title' AND left(sd.content,200) LIKE " + prefixArg + " ESCAPE '!'"
		if position.Score == 4 {
			tierWhere += " AND NOT (" + exactExpr + ")"
			scoreExpr = "4"
		} else {
			scoreExpr = "CASE WHEN " + exactExpr + " THEN 5 ELSE 4 END"
		}
		directExpr = "true"
	case workItemTierTitleContains:
		prefixArg := q.bind(searchLikeEscaper.Replace(parts) + "%")
		tierWhere = "sd.fragment_kind='title' AND sd.content LIKE " + containsArg + " ESCAPE '!' AND NOT (left(sd.content,200) LIKE " + prefixArg + " ESCAPE '!')"
		scoreExpr = "3"
		directExpr = "true"
	case workItemTierTitlePinyin:
		pattern := q.bind("%" + pinyin + "%")
		tierWhere = "sd.fragment_kind='title' AND (sd.pinyin LIKE " + pattern + " OR sd.initials LIKE " + pattern + ") AND NOT (sd.content LIKE " + containsArg + " ESCAPE '!')"
		scoreExpr = "2"
		directExpr = "false"
	case workItemTierBody:
		var bodyKinds []string
		if hasDesc {
			bodyKinds = append(bodyKinds, "description")
		}
		if hasComment {
			bodyKinds = append(bodyKinds, "comment")
		}
		tierWhere = "sd.fragment_kind=ANY(" + q.bind(bodyKinds) + "::text[]) AND sd.content LIKE " + containsArg + " ESCAPE '!'"
		scoreExpr = "1"
		directExpr = "true"
	}

	cursorWhere := ""
	if position.Score != 0 {
		switch tier {
		case workItemTierShortTitle, workItemTierTitlePrefix:
			if position.Score == 5 {
				cursorWhere = ` AND (c.score,COALESCE(r.updated_at,r.created_at),c.project_id COLLATE "C",c.object_id COLLATE "C") < (5,` +
					q.bind(position.UpdatedAt) + `::timestamptz,` + q.bind(position.ProjectID) + `::text,` + q.bind(position.ID) + `::text)`
			} else if position.Score == 4 {
				cursorWhere = ` AND (COALESCE(r.updated_at,r.created_at),c.project_id COLLATE "C",c.object_id COLLATE "C") < (` +
					q.bind(position.UpdatedAt) + `::timestamptz,` + q.bind(position.ProjectID) + `::text,` + q.bind(position.ID) + `::text)`
			}
		case workItemTierTitleContains:
			if position.Score == 3 {
				cursorWhere = ` AND (COALESCE(r.updated_at,r.created_at),c.project_id COLLATE "C",c.object_id COLLATE "C") < (` +
					q.bind(position.UpdatedAt) + `::timestamptz,` + q.bind(position.ProjectID) + `::text,` + q.bind(position.ID) + `::text)`
			}
		case workItemTierTitlePinyin:
			if position.Score == 2 {
				cursorWhere = ` AND (COALESCE(r.updated_at,r.created_at),c.project_id COLLATE "C",c.object_id COLLATE "C") < (` +
					q.bind(position.UpdatedAt) + `::timestamptz,` + q.bind(position.ProjectID) + `::text,` + q.bind(position.ID) + `::text)`
			}
		case workItemTierBody:
			if position.Score == 1 {
				cursorWhere = ` AND (COALESCE(r.updated_at,r.created_at),c.project_id COLLATE "C",c.object_id COLLATE "C") < (` +
					q.bind(position.UpdatedAt) + `::timestamptz,` + q.bind(position.ProjectID) + `::text,` + q.bind(position.ID) + `::text)`
			}
		}
	}

	visJoins, visWhere := q.workItemVisibilityJoinsAndWhere("rc.admin")
	extraVisibleWhere := ""
	if tier == workItemTierBody {
		extraVisibleWhere = " AND " + q.workItemBodyFragmentReadable("r", "rc.fragment_kind", "rc.fragment_id", "rc.admin", hasDesc, hasComment)
		if hasTitle {
			titleMatch := q.workItemTitleAnyMatchPredicate("title_doc", containsArg, pinyin)
			extraVisibleWhere += ` AND NOT EXISTS (
				SELECT 1 FROM search_documents title_doc
				WHERE (title_doc.tenant_id,title_doc.project_id,title_doc.object_kind,title_doc.object_id,title_doc.fragment_kind,title_doc.fragment_id)
					=(` + q.tenant + `,rc.project_id,'work_item',rc.object_id,'title','')
					AND ` + titleMatch + `
			)`
		}
	}

	// Build outer page selection (DISTINCT ON for body tier so multiple description/comment
	// fragments on the same work item collapse in streaming O(1) memory along the sort order).
	// Omit score from ORDER BY when this tier emits a constant score; otherwise PostgreSQL
	// strips the constant from the inner sort pathkeys and adds a redundant outer top-N sort
	// above the LATERAL visibility join.
	variableScore := (tier == workItemTierShortTitle || tier == workItemTierTitlePrefix) && position.Score != 4
	pageSelectPrefix := "SELECT"
	pageOrder := `ORDER BY rc.updated_at DESC,rc.project_id COLLATE "C" DESC,rc.object_id COLLATE "C" DESC`
	if variableScore {
		pageOrder = `ORDER BY rc.score DESC,rc.updated_at DESC,rc.project_id COLLATE "C" DESC,rc.object_id COLLATE "C" DESC`
	} else if tier == workItemTierBody {
		pageSelectPrefix = `SELECT DISTINCT ON (rc.updated_at,rc.project_id COLLATE "C",rc.object_id COLLATE "C")`
		pageOrder = `ORDER BY rc.updated_at DESC,rc.project_id COLLATE "C" DESC,rc.object_id COLLATE "C" DESC,rc.fragment_kind COLLATE "C" ASC,rc.fragment_id COLLATE "C" ASC`
	}

	// Compute matchedScopes ONLY on the <= limit rows returned by this tier.
	titleMatchedExpr := "true"
	if tier == workItemTierBody {
		titleMatchedExpr = "false"
	}
	descMatchedExpr := "false"
	if hasDesc {
		descMatchedExpr = `(page.fragment_kind='description' OR EXISTS (
			SELECT 1 FROM search_documents sd
			JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)=(page.tenant_id,page.project_id,page.type_id,sd.fragment_id)
			WHERE (sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind)=(page.tenant_id,page.project_id,'work_item',page.object_id,'description')
				AND sd.content LIKE ` + containsArg + ` ESCAPE '!'
				AND field.kind IN ` + recordSearchTextFieldKinds + ` AND jsonb_typeof(page.attributes->field.id)='string'
				AND ` + recordFieldReadableSQL("page", "field", q.member, "page.admin") + `
		))`
	}
	commentMatchedExpr := "false"
	if hasComment {
		commentMatchedExpr = `(page.fragment_kind='comment' OR EXISTS (
			SELECT 1 FROM search_documents sd
			JOIN record_comments comment ON (comment.tenant_id,comment.project_id,comment.record_id)=(page.tenant_id,page.project_id,page.id)
				AND comment.id=CASE WHEN pg_input_is_valid(sd.fragment_id,'uuid') THEN sd.fragment_id::uuid END
				AND comment.deleted_at IS NULL
			WHERE (sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind)=(page.tenant_id,page.project_id,'work_item',page.object_id,'comment')
				AND sd.content LIKE ` + containsArg + ` ESCAPE '!'
		))`
	}

	// For title tiers, fragment_kind='title' and fragment_id='' are constants, so
	// selecting constants instead of sd.fragment_kind/sd.fragment_id keeps
	// search_documents_title_prefix on a true Index-Only Scan and avoids carrying
	// redundant string columns through the sort.
	candFragCols := `'title'::text AS fragment_kind,''::text AS fragment_id`
	rankedOrder := `ORDER BY r.updated_at DESC,c.project_id COLLATE "C" DESC,c.object_id COLLATE "C" DESC`
	if variableScore {
		rankedOrder = `ORDER BY c.score DESC,r.updated_at DESC,c.project_id COLLATE "C" DESC,c.object_id COLLATE "C" DESC`
	} else if tier == workItemTierBody {
		candFragCols = `sd.fragment_kind,sd.fragment_id`
		rankedOrder = `ORDER BY r.updated_at DESC,c.project_id COLLATE "C" DESC,c.object_id COLLATE "C" DESC,c.fragment_kind COLLATE "C" ASC,c.fragment_id COLLATE "C" ASC`
	}

	// Stage 1 (ranked_candidates) fetches only sort-key columns from records without
	// carrying attributes, flows, or visibility rules through the sort; OFFSET 0
	// prevents subquery pull-up without materializing a tuplestore, and LIMIT 1
	// inside the correlated LATERAL prevents decorrelation so PostgreSQL probes
	// records via primary key and evaluates full visibility strictly in sorted order,
	// stopping immediately once LIMIT visible rows are found.
	statement := `WITH ` + scopeCTE + `,
		tier_candidates AS NOT MATERIALIZED (
			SELECT ` + q.tenant + `::text AS tenant_id,sd.project_id,sd.object_id,
				CASE WHEN pg_input_is_valid(sd.object_id,'uuid') THEN sd.object_id::uuid END AS record_id,
				` + candFragCols + `,` + scoreExpr + ` AS score,` + directExpr + ` AS direct
			FROM search_documents sd
			WHERE sd.tenant_id=` + q.tenant + ` AND sd.project_id=ANY(` + projectIDsArg + `::text[])
				AND sd.object_kind='work_item' AND ` + tierWhere + `
			OFFSET 0
		),
		ranked_candidates AS NOT MATERIALIZED (
			SELECT c.project_id,scope.space_id,scope.admin,c.object_id,c.record_id,
				c.fragment_kind,c.fragment_id,c.score,c.direct,r.updated_at
			FROM tier_candidates c
			JOIN search_scope scope ON scope.project_id=c.project_id
			JOIN LATERAL (
				SELECT COALESCE(r.updated_at,r.created_at) AS updated_at
				FROM records r
				WHERE c.record_id IS NOT NULL
					AND r.tenant_id=c.tenant_id AND r.project_id=c.project_id AND r.id=c.record_id
					AND ` + q.workItemCheapRecordFilters("r") + cursorWhere + `
				LIMIT 1
			) r ON true
			` + rankedOrder + `
			OFFSET 0
		),
		page AS (
			` + pageSelectPrefix + ` ` + q.tenant + `::text AS tenant_id,rc.project_id,rc.space_id,rc.admin,
				rc.object_id,rc.record_id AS id,rc.fragment_kind,rc.fragment_id,rc.score,rc.direct,rc.updated_at,
				visible.title,visible.type_id,visible.status,visible.status_category,visible.archived,visible.created_at,visible.attributes
			FROM ranked_candidates rc
			JOIN LATERAL (
				SELECT r.title,r.type_id,r.status,COALESCE(matching_status.category,'') AS status_category,
					r.archived_at IS NOT NULL AS archived,r.created_at,r.attributes
				FROM records r
				` + visJoins + `
				WHERE r.tenant_id=` + q.tenant + ` AND r.project_id=rc.project_id AND r.id=rc.record_id
					AND r.deleted_at IS NULL
					AND ` + visWhere + extraVisibleWhere + `
				LIMIT 1
			) visible ON true
			` + pageOrder + `
			LIMIT ` + q.bind(limit) + `::int
		)
		SELECT COALESCE(jsonb_agg(jsonb_build_object(
			'kind','work_item','id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
			'ownerKind','','ownerId','','title',page.title,'typeId',page.type_id,'status',page.status,
			'statusCategory',page.status_category,'archived',page.archived,'createdAt',page.created_at,'updatedAt',page.updated_at,
			'score',page.score,'direct',page.direct,'content',document.content,
			'titleMatched',` + titleMatchedExpr + `,'descriptionMatched',` + descMatchedExpr + `,'commentMatched',` + commentMatchedExpr + `
		) ORDER BY page.score DESC,page.updated_at DESC,page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
		FROM page
		JOIN LATERAL (
			SELECT sd.content FROM search_documents sd
			WHERE (sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id)
				=(page.tenant_id,page.project_id,'work_item',page.object_id,page.fragment_kind,page.fragment_id)
		) document ON true`

	var raw []byte
	if err := tx.QueryRowContext(ctx, statement, q.args...).Scan(&raw); err != nil {
		return nil, err
	}
	var rows []searchPageRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func countWorkItemMatches(
	ctx context.Context, tx *sql.Tx, actor Principal, access globalSearchAccess,
	input GlobalSearchInput, projects workItemProjectScope,
	runeLen int, hasTitle, hasDesc, hasComment bool, pinyin string,
	knownPrefixCount, knownTitleOtherCount int,
) (int, error) {
	capLimit := searchTotalCap + 1
	total := 0

	// Part A: visible work items matching title prefix (scores 5 and 4; at most one title
	// fragment per record, so counting streams directly with LIMIT without deduplication).
	if hasTitle {
		if knownPrefixCount >= 0 {
			total += knownPrefixCount
		} else {
			n, err := countWorkItemPartition(ctx, tx, actor, access, input, projects, workItemCountPrefix, hasTitle, hasDesc, hasComment, pinyin, capLimit-total)
			if err != nil {
				return 0, err
			}
			total += n
		}
		if total >= capLimit || runeLen < 3 {
			return total, nil
		}
		// Part B1: visible work items matching non-prefix title (contains or pinyin, scores 3 and 2).
		if knownTitleOtherCount >= 0 {
			total += knownTitleOtherCount
		} else {
			n, err := countWorkItemPartition(ctx, tx, actor, access, input, projects, workItemCountTitleOther, hasTitle, hasDesc, hasComment, pinyin, capLimit-total)
			if err != nil {
				return 0, err
			}
			total += n
		}
		if total >= capLimit {
			return total, nil
		}
	}

	// Part B2: visible distinct work items matching description/comment only (score 1, excluding
	// any work item whose title already matched in Part A or Part B1).
	if hasDesc || hasComment {
		n, err := countWorkItemPartition(ctx, tx, actor, access, input, projects, workItemCountBodyOnly, hasTitle, hasDesc, hasComment, pinyin, capLimit-total)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

type workItemCountPart int

const (
	workItemCountPrefix workItemCountPart = iota
	workItemCountTitleOther
	workItemCountBodyOnly
)

func countWorkItemPartition(
	ctx context.Context, tx *sql.Tx, actor Principal, access globalSearchAccess,
	input GlobalSearchInput, projects workItemProjectScope, part workItemCountPart,
	hasTitle, hasDesc, hasComment bool, pinyin string, limit int,
) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	q, projectIDsArg, scopeCTE := newWorkItemSQL(actor, access, input, projects)
	parts := input.Query

	var fragWhere, extraVisibleWhere string
	var distinctSelect string
	switch part {
	case workItemCountPrefix:
		prefixArg := q.bind(searchLikeEscaper.Replace(parts) + "%")
		fragWhere = "sd.fragment_kind='title' AND left(sd.content,200) LIKE " + prefixArg + " ESCAPE '!'"
		distinctSelect = "SELECT 1"
	case workItemCountTitleOther:
		prefixArg := q.bind(searchLikeEscaper.Replace(parts) + "%")
		containsArg := q.bind("%" + searchLikeEscaper.Replace(parts) + "%")
		titleMatch := q.workItemTitleAnyMatchPredicate("sd", containsArg, pinyin)
		fragWhere = "sd.fragment_kind='title' AND " + titleMatch + " AND NOT (left(sd.content,200) LIKE " + prefixArg + " ESCAPE '!')"
		distinctSelect = "SELECT 1"
	case workItemCountBodyOnly:
		containsArg := q.bind("%" + searchLikeEscaper.Replace(parts) + "%")
		var bodyKinds []string
		if hasDesc {
			bodyKinds = append(bodyKinds, "description")
		}
		if hasComment {
			bodyKinds = append(bodyKinds, "comment")
		}
		fragWhere = "sd.fragment_kind=ANY(" + q.bind(bodyKinds) + "::text[]) AND sd.content LIKE " + containsArg + " ESCAPE '!'"
		extraVisibleWhere = " AND " + q.workItemBodyFragmentReadable("r", "sd.fragment_kind", "sd.fragment_id", "scope.admin", hasDesc, hasComment)
		if hasTitle {
			titleMatch := q.workItemTitleAnyMatchPredicate("title_doc", containsArg, pinyin)
			extraVisibleWhere += ` AND NOT EXISTS (
				SELECT 1 FROM search_documents title_doc
				WHERE (title_doc.tenant_id,title_doc.project_id,title_doc.object_kind,title_doc.object_id,title_doc.fragment_kind,title_doc.fragment_id)
					=(` + q.tenant + `,sd.project_id,'work_item',sd.object_id,'title','')
					AND ` + titleMatch + `
			)`
		}
		distinctSelect = "SELECT DISTINCT sd.project_id,sd.object_id"
	}

	countFragCols := `'title'::text AS fragment_kind,''::text AS fragment_id`
	if part == workItemCountBodyOnly {
		countFragCols = `sd.fragment_kind,sd.fragment_id`
	}
	visJoins, visWhere := q.workItemVisibilityJoinsAndWhere("scope.admin")
	statement := `WITH ` + scopeCTE + `,
		count_candidates AS NOT MATERIALIZED (
			SELECT ` + q.tenant + `::text AS tenant_id,sd.project_id,sd.object_id,
				CASE WHEN pg_input_is_valid(sd.object_id,'uuid') THEN sd.object_id::uuid END AS record_id,
				` + countFragCols + `
			FROM search_documents sd
			WHERE sd.tenant_id=` + q.tenant + ` AND sd.project_id=ANY(` + projectIDsArg + `::text[])
				AND sd.object_kind='work_item' AND ` + fragWhere + `
			OFFSET 0
		)
		SELECT count(*)::int FROM (
			` + distinctSelect + `
			FROM count_candidates sd
			JOIN search_scope scope ON scope.project_id=sd.project_id
			JOIN LATERAL (
				SELECT 1
				FROM records r
				` + visJoins + `
				WHERE sd.record_id IS NOT NULL
					AND r.tenant_id=sd.tenant_id AND r.project_id=sd.project_id AND r.id=sd.record_id
					AND ` + q.workItemCheapRecordFilters("r") + `
					AND ` + visWhere + extraVisibleWhere + `
				LIMIT 1
			) visible ON true
			LIMIT ` + strconv.Itoa(limit) + `
		) visible_count`

	var count int
	if err := tx.QueryRowContext(ctx, statement, q.args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// workItemRows is used by recent_search.go to apply current work-item visibility
// rules to a bounded list of up to 100 recent search entries.
func (q *globalSearchSQL) workItemRows() string {
	const updatedAt = "COALESCE(r.updated_at,r.created_at)"
	filters := q.dateFilter("r.created_at", updatedAt)
	if len(q.input.TypeIDs) > 0 {
		filters += " AND r.type_id=ANY(" + q.bind(q.input.TypeIDs) + "::text[])"
	}
	if len(q.input.CreatorIDs) > 0 {
		filters += " AND r.created_by_member_id=ANY(" + q.bind(q.input.CreatorIDs) + "::text[])"
	}
	if len(q.input.ParticipantIDs) > 0 {
		filters += ` AND EXISTS (
			SELECT 1 FROM unnest(` + q.bind(q.input.ParticipantIDs) + `::text[]) AS participant(member_id)
			WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
		)`
	}
	if !q.input.IncludeArchived || q.application {
		filters += " AND r.archived_at IS NULL"
	}
	if !q.input.IncludeCompleted {
		filters += " AND matching_status.category IS DISTINCT FROM 'done'"
	}

	fragmentReadable := "hit.fragment_kind='title'"
	if !q.titleOnly && slices.Contains(q.input.MatchScopes, "description") {
		fragmentReadable += ` OR (hit.fragment_kind='description' AND EXISTS (
		SELECT 1 FROM field_defs field
		WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,hit.fragment_id)
			AND field.kind IN ` + recordSearchTextFieldKinds + ` AND jsonb_typeof(r.attributes->field.id)='string'
			AND ` + recordFieldReadableSQL("r", "field", q.member, "hit.admin") + `
	))`
	}
	// The work item comment endpoint permits members only.
	if !q.application && !q.titleOnly && slices.Contains(q.input.MatchScopes, "comment") {
		fragmentReadable += ` OR (hit.fragment_kind='comment' AND EXISTS (
			SELECT 1 FROM record_comments comment
			WHERE (comment.tenant_id,comment.project_id,comment.record_id)=(r.tenant_id,r.project_id,r.id)
				AND comment.id=CASE WHEN hit.fragment_kind='comment' AND pg_input_is_valid(hit.fragment_id,'uuid')
					THEN hit.fragment_id::uuid END
				AND comment.deleted_at IS NULL
		))`
	}

	return `WITH scoped_work_item_hits AS MATERIALIZED (
		SELECT hit.*,scope.space_id,scope.admin
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
		WHERE hit.object_kind='work_item'
	)
	SELECT hit.object_kind,hit.object_id,r.project_id,hit.space_id,''::text,''::text,
		r.title,r.type_id,r.status,COALESCE(matching_status.category,''),r.archived_at IS NOT NULL,
		r.created_at,` + updatedAt + `,hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,r.project_id
	FROM scoped_work_item_hits hit
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(hit.tenant_id,hit.project_id,
		CASE WHEN pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END)
		AND r.deleted_at IS NULL
	LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
		=(r.tenant_id,r.project_id,r.type_id)
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	LEFT JOIN LATERAL (
		SELECT status.item->>'category' AS category
		FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
		WHERE status.item->>'id'=r.status
		LIMIT 1
	) matching_status ON true
	WHERE (hit.admin OR (visible_type.id IS NOT NULL AND ` + recordTypeVisibilitySQL("r", "visible_type", q.member) + `))` +
		" AND (" + fragmentReadable + ")" + filters
}
