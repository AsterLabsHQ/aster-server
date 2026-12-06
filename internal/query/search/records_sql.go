package search

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
)

const (
	recordSearchTextFieldKinds = "('text','rich_text')"

	sqlSearchPageOrder   = `score DESC,visible_updated_at DESC,object_kind COLLATE "C" DESC,project_id COLLATE "C" DESC,object_id COLLATE "C" DESC`
	sqlSearchPageColumns = `project_id,object_kind,object_id`

	sqlScopesMemberFiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
		FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
		WHERE member.tenant_id=$1 AND member.member_id=$2
	),
	search_projects AS NOT MATERIALIZED (
		SELECT * FROM search_authorized_projects
		WHERE ($3::text[] IS NULL OR id=ANY($3::text[]))
			AND ($4::text[] IS NULL OR space_id=ANY($4::text[]))
	)`

	sqlScopesAppFiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,false AS admin
		FROM application_project_grants grant_row JOIN active_projects p ON (p.tenant_id,p.id)=(grant_row.tenant_id,grant_row.project_id)
		WHERE grant_row.tenant_id=$1 AND grant_row.installation_id=$2
	),
	search_projects AS NOT MATERIALIZED (
		SELECT * FROM search_authorized_projects
		WHERE ($3::text[] IS NULL OR id=ANY($3::text[]))
			AND ($4::text[] IS NULL OR space_id=ANY($4::text[]))
	)`

	sqlScopesMemberUnfiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
		FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
		WHERE member.tenant_id=$1 AND member.member_id=$2
	),
	search_projects AS NOT MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true)`

	sqlScopesAppUnfiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,false AS admin
		FROM application_project_grants grant_row JOIN active_projects p ON (p.tenant_id,p.id)=(grant_row.tenant_id,grant_row.project_id)
		WHERE grant_row.tenant_id=$1 AND grant_row.installation_id=$2
	),
	search_projects AS NOT MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true)`

	// Work-item matched_search_fragments variants for suggest ($1=tenant, $2=actor, $3=limit, match params from $4).
	sqlWorkItemFragmentsSuggestLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title' AND left(sd.content,2)=$4
	)`

	sqlWorkItemFragmentsSuggestLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $5 ESCAPE '!'
	)`

	sqlWorkItemFragmentsSuggestContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$5 THEN 5
				WHEN sd.content LIKE $6 ESCAPE '!' THEN 4 WHEN sd.content LIKE $7 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $7 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($4::text[])
			AND sd.fragment_kind='title' AND (sd.content LIKE $7 ESCAPE '!')
	)`

	sqlWorkItemFragmentsSuggestContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$5 THEN 5
				WHEN sd.content LIKE $6 ESCAPE '!' THEN 4 WHEN sd.content LIKE $7 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $7 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($4::text[])
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $7 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $8 OR sd.initials LIKE $8)))
	)`

	// Work-item matched_search_fragments variants for search (base params $1..$20, match params from $21).
	sqlWorkItemFragmentsSearchLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$21 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title' AND left(sd.content,2)=$21
	)`

	sqlWorkItemFragmentsSearchLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$21 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $22 ESCAPE '!'
	)`

	sqlWorkItemFragmentsSearchTitleContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$22 THEN 5
				WHEN sd.content LIKE $23 ESCAPE '!' THEN 4 WHEN sd.content LIKE $24 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $24 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($21::text[])
			AND sd.fragment_kind='title' AND (sd.content LIKE $24 ESCAPE '!')
	)`

	sqlWorkItemFragmentsSearchTitleContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$22 THEN 5
				WHEN sd.content LIKE $23 ESCAPE '!' THEN 4 WHEN sd.content LIKE $24 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $24 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($21::text[])
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $24 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $25 OR sd.initials LIKE $25)))
	)`

	// Multi-scope member search: $21=scopedProjectIDs, $22=matchScopes, $23=allowDesc, $24=allowComment, $25=exact, $26=prefix, $27=contains, [$28=pinyin]
	sqlWorkItemFragmentsSearchMultiMemberContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$25 THEN 5
				WHEN sd.content LIKE $26 ESCAPE '!' THEN 4 WHEN sd.content LIKE $27 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $27 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($21::text[])
			AND sd.fragment_kind=ANY($22::text[]) AND (sd.content LIKE $27 ESCAPE '!')
	)`

	sqlWorkItemFragmentsSearchMultiMemberContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$25 THEN 5
				WHEN sd.content LIKE $26 ESCAPE '!' THEN 4 WHEN sd.content LIKE $27 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $27 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($21::text[])
			AND sd.fragment_kind=ANY($22::text[])
			AND ((sd.content LIKE $27 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $28 OR sd.initials LIKE $28)))
	)`

	// Multi-scope app search: $21=scopedProjectIDs, $22=matchScopes, $23=allowDesc, $24=exact, $25=prefix, $26=contains, [$27=pinyin]
	sqlWorkItemFragmentsSearchMultiAppContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$24 THEN 5
				WHEN sd.content LIKE $25 ESCAPE '!' THEN 4 WHEN sd.content LIKE $26 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $26 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($21::text[])
			AND sd.fragment_kind=ANY($22::text[]) AND (sd.content LIKE $26 ESCAPE '!')
	)`

	sqlWorkItemFragmentsSearchMultiAppContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$24 THEN 5
				WHEN sd.content LIKE $25 ESCAPE '!' THEN 4 WHEN sd.content LIKE $26 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $26 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($21::text[])
			AND sd.fragment_kind=ANY($22::text[])
			AND ((sd.content LIKE $26 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $27 OR sd.initials LIKE $27)))
	)`

	sqlWorkItemVisibleHeader = `, visible_search_fragments(object_kind,object_id,project_id,space_id,owner_kind,owner_id,title,type_id,status,status_category,
			archived,created_at,updated_at,fragment_kind,fragment_id,score,direct,document_project_id) AS (
		WITH scoped_work_item_hits AS MATERIALIZED (
			SELECT hit.*,scope.space_id,scope.admin
			FROM matched_search_fragments hit
			JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
			WHERE hit.object_kind='work_item'
		)
		SELECT hit.object_kind,hit.object_id,r.project_id,hit.space_id,''::text,''::text,
			r.title,r.type_id,r.status,COALESCE(matching_status.category,''),r.archived_at IS NOT NULL,
			r.created_at,GREATEST(r.created_at,r.record_header_changed_at),hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,r.project_id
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
		WHERE (hit.admin OR (visible_type.id IS NOT NULL AND `

	sqlWorkItemSuggestTail = `)) AND (hit.fragment_kind='title') AND r.archived_at IS NULL AND matching_status.category IS DISTINCT FROM 'done')`

	sqlWorkItemSearchFilters = ` AND ($5::timestamptz IS NULL OR r.created_at>=$5::timestamptz)
		AND ($6::timestamptz IS NULL OR r.created_at<=$6::timestamptz)
		AND ($9::text[] IS NULL OR r.type_id=ANY($9::text[]))
		AND ($10::text[] IS NULL OR r.created_by_member_id=ANY($10::text[]))
		AND ($11::text[] IS NULL OR EXISTS (
			SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
			WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
		))
		AND ($12::boolean OR r.archived_at IS NULL)
		AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done'))`

	sqlWorkItemSearchTitleOnlyMid = `)) AND (hit.fragment_kind='title')` + sqlWorkItemSearchFilters

	sqlWorkItemDescFragmentPrefix = `)) AND (hit.fragment_kind='title' OR ($23::boolean AND hit.fragment_kind='description' AND EXISTS (
		SELECT 1 FROM field_defs field
		WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,hit.fragment_id)
			AND field.kind IN ` + recordSearchTextFieldKinds + ` AND jsonb_typeof(r.attributes->field.id)='string'
			AND `

	sqlWorkItemCommentFragmentSuffix = `)) OR ($24::boolean AND hit.fragment_kind='comment' AND EXISTS (
			SELECT 1 FROM record_comments comment
			WHERE (comment.tenant_id,comment.project_id,comment.record_id)=(r.tenant_id,r.project_id,r.id)
				AND comment.id=CASE WHEN hit.fragment_kind='comment' AND pg_input_is_valid(hit.fragment_id,'uuid')
					THEN hit.fragment_id::uuid END
				AND comment.deleted_at IS NULL
		)))` + sqlWorkItemSearchFilters

	sqlWorkItemAppFragmentSuffix = `)))` + sqlWorkItemSearchFilters

	sqlSearchObjectsTitleOnly = `, search_objects AS (
		SELECT fragment.*,true AS title_matched,false AS description_matched,false AS comment_matched
		FROM visible_search_fragments fragment
	)`

	sqlSearchObjectsMulti = `, search_objects AS (
		SELECT DISTINCT ON (` + sqlSearchPageColumns + `) fragment.*,
			bool_or(fragment_kind='title') OVER object_key AS title_matched,
			bool_or(fragment_kind='description') OVER object_key AS description_matched,
			bool_or(fragment_kind='comment') OVER object_key AS comment_matched
		FROM visible_search_fragments fragment
		WINDOW object_key AS (PARTITION BY ` + sqlSearchPageColumns + `)
		ORDER BY ` + sqlSearchPageColumns + `,score DESC, fragment_kind COLLATE "C",fragment_id COLLATE "C"
	)`

	sqlWorkItemTimedPrefix = `, search_timed_objects AS (
		SELECT item.*,GREATEST(item.updated_at, visible_field_time.changed_at) AS visible_updated_at
		FROM search_objects item LEFT JOIN LATERAL (
			SELECT max(clock.changed_at) AS changed_at
			FROM (SELECT $1::text AS tenant_id, item.project_id,
				CASE WHEN item.object_kind='work_item' THEN item.object_id::uuid END AS id) coordinate
			JOIN search_projects scope ON (scope.tenant_id,scope.id)=(coordinate.tenant_id,coordinate.project_id)
			JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id)=
				(coordinate.tenant_id,coordinate.project_id,coordinate.id)
			JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)=
				(clock.tenant_id,clock.project_id,item.type_id,clock.field_id)
			WHERE clock.changed_at > item.updated_at AND `

	sqlWorkItemTimedSuggestSuffix = `) visible_field_time ON true
		WHERE true
	)`

	sqlWorkItemTimedSearchSuffix = `) visible_field_time ON true
		WHERE ($7::timestamptz IS NULL OR GREATEST(item.updated_at, visible_field_time.changed_at)>=$7::timestamptz)
			AND ($8::timestamptz IS NULL OR GREATEST(item.updated_at, visible_field_time.changed_at)<=$8::timestamptz)
	)`

	// Final page + lateral content lookup:
	// - Suggest: limit is $3, no cursor, count is 0.
	// - Search work_items: limit is $14, cursor is $15..$20, count capped at 1001.
	sqlPageFooterBody = `COALESCE(jsonb_agg(jsonb_build_object(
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
			WHERE (document.tenant_id,document.object_kind,document.object_id,document.fragment_kind,document.fragment_id)
				=($1,page.object_kind,page.object_id,page.fragment_kind,page.fragment_id)
				AND document.project_id=page.document_project_id
			UNION ALL
			SELECT document.content FROM search_documents document
			WHERE (document.tenant_id,document.object_kind,document.object_id,document.fragment_kind,document.fragment_id)
				=($1,page.object_kind,page.object_id,page.fragment_kind,page.fragment_id)
				AND page.document_project_id='' AND document.project_id IS NULL
		) document ON true`

	sqlPageSelectSuggest = `, search_page AS (
			SELECT * FROM search_timed_objects ORDER BY ` + sqlSearchPageOrder + ` LIMIT $3::int
		)
		SELECT 0, ` + sqlPageFooterBody

	sqlPageSelectWorkItemSearch = `, search_page AS (
			SELECT * FROM search_timed_objects
			WHERE (NOT $15::boolean OR (score,visible_updated_at,object_kind COLLATE "C",project_id COLLATE "C",object_id COLLATE "C") <
				($16::int,$17::timestamptz,$18::text,$19::text,$20::text))
			ORDER BY ` + sqlSearchPageOrder + ` LIMIT $14::int
		)
		SELECT (SELECT count(*)::int FROM (SELECT 1 FROM search_timed_objects LIMIT 1001) visible_total), ` + sqlPageFooterBody
)

// The ID list is resolved from the same authorization CTE and transaction
// snapshot as the main query. Binding it to document selection lets PostgreSQL
// estimate the scoped match before it joins and filters individual work items.
func workItemProjectIDs(ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool, projectIDs, spaceIDs []string) ([]string, error) {
	var rows *sql.Rows
	var err error
	if application {
		rows, err = tx.QueryContext(ctx, `/* search project ids */ `+sqlScopesAppFiltered+` SELECT id FROM search_projects`,
			subject.TenantID(), subject.InstallationID(), optionalTextArray(projectIDs), optionalTextArray(spaceIDs))
	} else {
		rows, err = tx.QueryContext(ctx, `/* search project ids */ `+sqlScopesMemberFiltered+` SELECT id FROM search_projects`,
			subject.TenantID(), subject.MemberID(), optionalTextArray(projectIDs), optionalTextArray(spaceIDs))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func execWorkItemSearch(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	input GlobalSearchInput, position searchPosition, mode searchMatchMode, pinyin string,
	scopedProjectIDs []string, titleOnly, suggest bool,
) (int, []byte, error) {
	exact := input.Query
	escaped := searchLikeEscaper.Replace(exact)
	prefix := escaped + "%"
	contains := "%" + escaped + "%"
	pinyinPattern := "%" + pinyin + "%"

	if suggest {
		return execWorkItemSuggest(ctx, tx, subject, application, mode, scopedProjectIDs, exact, prefix, contains, pinyinPattern, input.Limit)
	}

	limit := input.Limit + 1
	includeArchived := input.IncludeArchived && !application
	actorID := subject.MemberID()
	if application {
		actorID = subject.InstallationID()
	}
	base := []any{
		subject.TenantID(),
		actorID,
		optionalTextArray(input.ProjectIDs),
		optionalTextArray(input.SpaceIDs),
		optionalTime(input.CreatedFrom),
		optionalTime(input.CreatedTo),
		optionalTime(input.UpdatedFrom),
		optionalTime(input.UpdatedTo),
		optionalTextArray(input.TypeIDs),
		optionalTextArray(input.CreatorIDs),
		optionalTextArray(input.ParticipantIDs),
		includeArchived,
		input.IncludeCompleted,
		limit,
		position.Score != 0,
		position.Score,
		position.UpdatedAt,
		position.Kind,
		position.ProjectID,
		position.ID,
	}

	if titleOnly {
		return execWorkItemSearchTitleOnly(ctx, tx, application, mode, base, scopedProjectIDs, exact, prefix, contains, pinyinPattern)
	}
	allowDesc := slices.Contains(input.MatchScopes, "description")
	allowComment := !application && slices.Contains(input.MatchScopes, "comment")
	return execWorkItemSearchMulti(ctx, tx, application, mode, base, scopedProjectIDs, input.MatchScopes, allowDesc, allowComment, exact, prefix, contains, pinyinPattern)
}

func execWorkItemSuggest(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	mode searchMatchMode, scopedProjectIDs []string, exact, prefix, contains, pinyinPattern string, limit int,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("scope.admin"))
		tail := sqlWorkItemVisibleHeader + typeVis + sqlWorkItemSuggestTail + sqlSearchObjectsTitleOnly +
			sqlWorkItemTimedPrefix + fieldTime + sqlWorkItemTimedSuggestSuffix + sqlPageSelectSuggest
		switch mode {
		case matchLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlWorkItemFragmentsSuggestLen2+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact).Scan(&total, &raw)
		case matchLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlWorkItemFragmentsSuggestLen1+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix).Scan(&total, &raw)
		case matchContainsPinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlWorkItemFragmentsSuggestContainsPinyin+tail,
				subject.TenantID(), subject.InstallationID(), limit, scopedProjectIDs, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlWorkItemFragmentsSuggestContains+tail,
				subject.TenantID(), subject.InstallationID(), limit, scopedProjectIDs, exact, prefix, contains).Scan(&total, &raw)
		}
		return total, raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("scope.admin"))
	tail := sqlWorkItemVisibleHeader + typeVis + sqlWorkItemSuggestTail + sqlSearchObjectsTitleOnly +
		sqlWorkItemTimedPrefix + fieldTime + sqlWorkItemTimedSuggestSuffix + sqlPageSelectSuggest
	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlWorkItemFragmentsSuggestLen2+tail,
			subject.TenantID(), subject.MemberID(), limit, exact).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlWorkItemFragmentsSuggestLen1+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlWorkItemFragmentsSuggestContainsPinyin+tail,
			subject.TenantID(), subject.MemberID(), limit, scopedProjectIDs, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlWorkItemFragmentsSuggestContains+tail,
			subject.TenantID(), subject.MemberID(), limit, scopedProjectIDs, exact, prefix, contains).Scan(&total, &raw)
	}
	return total, raw, err
}

func execWorkItemSearchTitleOnly(
	ctx context.Context, tx *sql.Tx, application bool, mode searchMatchMode,
	base []any, scopedProjectIDs []string, exact, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("scope.admin"))
		tail := sqlWorkItemVisibleHeader + typeVis + sqlWorkItemSearchTitleOnlyMid + sqlSearchObjectsTitleOnly +
			sqlWorkItemTimedPrefix + fieldTime + sqlWorkItemTimedSearchSuffix + sqlPageSelectWorkItemSearch
		switch mode {
		case matchLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlWorkItemFragmentsSearchLen2+tail,
				append(base, exact)...).Scan(&total, &raw)
		case matchLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlWorkItemFragmentsSearchLen1+tail,
				append(base, exact, prefix)...).Scan(&total, &raw)
		case matchContainsPinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlWorkItemFragmentsSearchTitleContainsPinyin+tail,
				append(base, scopedProjectIDs, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlWorkItemFragmentsSearchTitleContains+tail,
				append(base, scopedProjectIDs, exact, prefix, contains)...).Scan(&total, &raw)
		}
		return total, raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("scope.admin"))
	tail := sqlWorkItemVisibleHeader + typeVis + sqlWorkItemSearchTitleOnlyMid + sqlSearchObjectsTitleOnly +
		sqlWorkItemTimedPrefix + fieldTime + sqlWorkItemTimedSearchSuffix + sqlPageSelectWorkItemSearch
	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlWorkItemFragmentsSearchLen2+tail,
			append(base, exact)...).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlWorkItemFragmentsSearchLen1+tail,
			append(base, exact, prefix)...).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlWorkItemFragmentsSearchTitleContainsPinyin+tail,
			append(base, scopedProjectIDs, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlWorkItemFragmentsSearchTitleContains+tail,
			append(base, scopedProjectIDs, exact, prefix, contains)...).Scan(&total, &raw)
	}
	return total, raw, err
}

func execWorkItemSearchMulti(
	ctx context.Context, tx *sql.Tx, application bool, mode searchMatchMode,
	base []any, scopedProjectIDs, matchScopes []string, allowDesc, allowComment bool,
	exact, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("hit.admin"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("scope.admin"))
		tail := sqlWorkItemVisibleHeader + typeVis + sqlWorkItemDescFragmentPrefix + descRead + sqlWorkItemAppFragmentSuffix +
			sqlSearchObjectsMulti + sqlWorkItemTimedPrefix + fieldTime + sqlWorkItemTimedSearchSuffix + sqlPageSelectWorkItemSearch
		if mode == matchContainsPinyin {
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlWorkItemFragmentsSearchMultiAppContainsPinyin+tail,
				append(base, scopedProjectIDs, matchScopes, allowDesc, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
		} else {
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlWorkItemFragmentsSearchMultiAppContains+tail,
				append(base, scopedProjectIDs, matchScopes, allowDesc, exact, prefix, contains)...).Scan(&total, &raw)
		}
		return total, raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("hit.admin"))
	fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("scope.admin"))
	tail := sqlWorkItemVisibleHeader + typeVis + sqlWorkItemDescFragmentPrefix + descRead + sqlWorkItemCommentFragmentSuffix +
		sqlSearchObjectsMulti + sqlWorkItemTimedPrefix + fieldTime + sqlWorkItemTimedSearchSuffix + sqlPageSelectWorkItemSearch
	if mode == matchContainsPinyin {
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlWorkItemFragmentsSearchMultiMemberContainsPinyin+tail,
			append(base, scopedProjectIDs, matchScopes, allowDesc, allowComment, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
	} else {
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlWorkItemFragmentsSearchMultiMemberContains+tail,
			append(base, scopedProjectIDs, matchScopes, allowDesc, allowComment, exact, prefix, contains)...).Scan(&total, &raw)
	}
	return total, raw, err
}
