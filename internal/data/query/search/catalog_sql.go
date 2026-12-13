package search

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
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

	// Shared catalog matched_search_fragments clauses.
	// Suggest uses $1=tenant, $2=actor, $3=limit, match params from $4.
	// Search uses $1..$15 base params ($9=limit, $10..$15=cursor), match params from $16.

	sqlProjectFragmentsSuggestLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2)=$4
	)`

	sqlProjectFragmentsSuggestLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $5 ESCAPE '!'
	)`

	sqlProjectFragmentsSuggestContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$4 THEN 5
				WHEN sd.content LIKE $5 ESCAPE '!' THEN 4 WHEN sd.content LIKE $6 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $6 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND (sd.content LIKE $6 ESCAPE '!')
	)`

	sqlProjectFragmentsSuggestContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$4 THEN 5
				WHEN sd.content LIKE $5 ESCAPE '!' THEN 4 WHEN sd.content LIKE $6 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $6 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $6 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $7 OR sd.initials LIKE $7)))
	)`

	sqlProjectFragmentsSearchLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$16 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2)=$16
	)`

	sqlProjectFragmentsSearchLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$16 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $17 ESCAPE '!'
	)`

	sqlProjectFragmentsSearchContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$16 THEN 5
				WHEN sd.content LIKE $17 ESCAPE '!' THEN 4 WHEN sd.content LIKE $18 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $18 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND (sd.content LIKE $18 ESCAPE '!')
	)`

	sqlProjectFragmentsSearchContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$16 THEN 5
				WHEN sd.content LIKE $17 ESCAPE '!' THEN 4 WHEN sd.content LIKE $18 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $18 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='project' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $18 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $19 OR sd.initials LIKE $19)))
	)`

	sqlViewFragmentsSuggestLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2)=$4
	)`

	sqlViewFragmentsSuggestLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $5 ESCAPE '!'
	)`

	sqlViewFragmentsSuggestContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$4 THEN 5
				WHEN sd.content LIKE $5 ESCAPE '!' THEN 4 WHEN sd.content LIKE $6 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $6 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND (sd.content LIKE $6 ESCAPE '!')
	)`

	sqlViewFragmentsSuggestContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$4 THEN 5
				WHEN sd.content LIKE $5 ESCAPE '!' THEN 4 WHEN sd.content LIKE $6 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $6 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $6 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $7 OR sd.initials LIKE $7)))
	)`

	sqlViewFragmentsSearchLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$16 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2)=$16
	)`

	sqlViewFragmentsSearchLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$16 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $17 ESCAPE '!'
	)`

	sqlViewFragmentsSearchContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$16 THEN 5
				WHEN sd.content LIKE $17 ESCAPE '!' THEN 4 WHEN sd.content LIKE $18 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $18 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND (sd.content LIKE $18 ESCAPE '!')
	)`

	sqlViewFragmentsSearchContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$16 THEN 5
				WHEN sd.content LIKE $17 ESCAPE '!' THEN 4 WHEN sd.content LIKE $18 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $18 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='view' AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $18 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $19 OR sd.initials LIKE $19)))
	)`

	sqlChartFragmentsSuggestLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2)=$4
	)`

	sqlChartFragmentsSuggestLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$4 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $5 ESCAPE '!'
	)`

	sqlChartFragmentsSuggestContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$4 THEN 5
				WHEN sd.content LIKE $5 ESCAPE '!' THEN 4 WHEN sd.content LIKE $6 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $6 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND (sd.content LIKE $6 ESCAPE '!')
	)`

	sqlChartFragmentsSuggestContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$4 THEN 5
				WHEN sd.content LIKE $5 ESCAPE '!' THEN 4 WHEN sd.content LIKE $6 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $6 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $6 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $7 OR sd.initials LIKE $7)))
	)`

	sqlChartFragmentsSearchLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$16 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2)=$16
	)`

	sqlChartFragmentsSearchLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.content=$16 THEN 5 ELSE 4 END AS score,true AS direct
		FROM search_documents sd LEFT JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE (sd.project_id IS NULL OR p.id IS NOT NULL) AND sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $17 ESCAPE '!'
	)`

	sqlChartFragmentsSearchContains = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$16 THEN 5
				WHEN sd.content LIKE $17 ESCAPE '!' THEN 4 WHEN sd.content LIKE $18 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $18 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title' AND (sd.content LIKE $18 ESCAPE '!')
	)`

	sqlChartFragmentsSearchContainsPinyin = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			CASE WHEN sd.fragment_kind<>'title' THEN 1 WHEN sd.content=$16 THEN 5
				WHEN sd.content LIKE $17 ESCAPE '!' THEN 4 WHEN sd.content LIKE $18 ESCAPE '!' THEN 3 ELSE 2 END AS score,
			(sd.content LIKE $18 ESCAPE '!') AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind IN ('chart','dashboard') AND sd.object_kind<>'work_item'
			AND sd.fragment_kind='title'
			AND ((sd.content LIKE $18 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $19 OR sd.initials LIKE $19)))
	)`

	// Catalog date filter on $5..$8 (used for search; omitted for suggest).
	sqlDateFilterP = ` AND ($5::timestamptz IS NULL OR COALESCE(p.created_at,'epoch'::timestamptz)>=$5::timestamptz)
		AND ($6::timestamptz IS NULL OR COALESCE(p.created_at,'epoch'::timestamptz)<=$6::timestamptz)
		AND ($7::timestamptz IS NULL OR COALESCE(p.search_metadata_changed_at,COALESCE(p.created_at,'epoch'::timestamptz))>=$7::timestamptz)
		AND ($8::timestamptz IS NULL OR COALESCE(p.search_metadata_changed_at,COALESCE(p.created_at,'epoch'::timestamptz))<=$8::timestamptz)`

	sqlDateFilterProjectViews = ` AND ($5::timestamptz IS NULL OR COALESCE(project_views.created_at,'epoch'::timestamptz)>=$5::timestamptz)
		AND ($6::timestamptz IS NULL OR COALESCE(project_views.created_at,'epoch'::timestamptz)<=$6::timestamptz)
		AND ($7::timestamptz IS NULL OR COALESCE(project_views.search_metadata_changed_at,COALESCE(project_views.created_at,'epoch'::timestamptz))>=$7::timestamptz)
		AND ($8::timestamptz IS NULL OR COALESCE(project_views.search_metadata_changed_at,COALESCE(project_views.created_at,'epoch'::timestamptz))<=$8::timestamptz)`

	sqlDateFilterV = ` AND ($5::timestamptz IS NULL OR COALESCE(v.created_at,'epoch'::timestamptz)>=$5::timestamptz)
		AND ($6::timestamptz IS NULL OR COALESCE(v.created_at,'epoch'::timestamptz)<=$6::timestamptz)
		AND ($7::timestamptz IS NULL OR COALESCE(v.search_metadata_changed_at,COALESCE(v.created_at,'epoch'::timestamptz))>=$7::timestamptz)
		AND ($8::timestamptz IS NULL OR COALESCE(v.search_metadata_changed_at,COALESCE(v.created_at,'epoch'::timestamptz))<=$8::timestamptz)`

	sqlDateFilterB = ` AND ($5::timestamptz IS NULL OR COALESCE(b.created_at,'epoch'::timestamptz)>=$5::timestamptz)
		AND ($6::timestamptz IS NULL OR COALESCE(b.created_at,'epoch'::timestamptz)<=$6::timestamptz)
		AND ($7::timestamptz IS NULL OR COALESCE(b.search_metadata_changed_at,COALESCE(b.created_at,'epoch'::timestamptz))>=$7::timestamptz)
		AND ($8::timestamptz IS NULL OR COALESCE(b.search_metadata_changed_at,COALESCE(b.created_at,'epoch'::timestamptz))<=$8::timestamptz)`

	sqlDateFilterChart = ` AND ($5::timestamptz IS NULL OR COALESCE(chart.created_at,'epoch'::timestamptz)>=$5::timestamptz)
		AND ($6::timestamptz IS NULL OR COALESCE(chart.created_at,'epoch'::timestamptz)<=$6::timestamptz)
		AND ($7::timestamptz IS NULL OR COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz))>=$7::timestamptz)
		AND ($8::timestamptz IS NULL OR COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz))<=$8::timestamptz)`

	// Reusable catalog authorization SQL fragments (member uses $2).
	sqlCatalogUUIDChart     = `CASE WHEN hit.object_kind='chart' AND pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END`
	sqlCatalogUUIDDashboard = `CASE WHEN hit.object_kind='dashboard' AND pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END`

	sqlAppProjectViewVisibility = `project_views.deleted_at IS NULL
		AND project_views.visibility='shared' AND project_views.access_mode='project'
		AND (NULLIF(project_views.settings->>'typeId','') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.id)=
			(project_views.tenant_id,project_views.project_id,project_views.settings->>'typeId') AND cardinality(kind.read_group_ids)=0))`

	sqlAppPanoramaChartVisibility = `v.deleted_at IS NULL AND v.visibility='shared' AND v.access_mode='space'
		AND jsonb_typeof(chart.query_definition->'panoramaPublication')='object' AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(COALESCE(NULLIF(chart.query_definition->'panoramaPublication'->'sources','null'::jsonb),'[]'::jsonb)) source(item)
			WHERE NOT EXISTS (SELECT 1 FROM search_authorized_projects granted
				JOIN entity_types kind ON (kind.tenant_id,kind.project_id)=(granted.tenant_id,granted.id)
				WHERE (granted.tenant_id,granted.id,kind.id)=(v.tenant_id,source.item->>'projectId',source.item->>'typeId')
					AND cardinality(kind.read_group_ids)=0)
		)`

	sqlProjectViewGrantJoinPrefix = ` LEFT JOIN LATERAL (
		SELECT $2::text AS member_id, candidate.role, candidate.is_direct
		FROM (
			SELECT grant_row.role, true AS is_direct FROM project_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.project_id,grant_row.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND grant_row.member_id = $2
			UNION ALL
			SELECT group_grant.role, false FROM project_view_group_grants group_grant
			WHERE (group_grant.tenant_id,group_grant.project_id,group_grant.view_id) =
				(project_views.tenant_id,project_views.project_id,project_views.id) AND `

	sqlProjectViewGrantJoinSuffix = `
		) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
	) view_grant ON project_views.visibility = 'shared'`

	sqlSavedViewAccessibleAndTypePrefix = `(project_views.deleted_at IS NULL AND (
			(project_views.visibility = 'private' AND project_views.created_by_member_id = $2)
			OR (project_views.visibility = 'shared' AND (scope.admin::boolean OR project_views.access_mode = 'project' OR view_grant.member_id IS NOT NULL))))
		AND (scope.admin::boolean OR NULLIF(project_views.settings->>'typeId', '') IS NULL OR EXISTS (
			SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) =
				(project_views.tenant_id, project_views.project_id, project_views.settings->>'typeId')
			AND (cardinality(kind.read_group_ids) = 0 OR `

	sqlSavedViewAccessibleAndTypeSuffix = `)))`

	sqlPanoramaMemberJoins = `
		JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
		JOIN space_effective_members m ON (m.tenant_id,m.space_id,m.member_id)=(v.tenant_id,v.space_id,$2)
		LEFT JOIN LATERAL (
			SELECT candidate.role, candidate.is_direct
			FROM (
				SELECT grant_row.role, true AS is_direct FROM panorama_view_member_grants grant_row
				WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.member_id) = (v.tenant_id,v.id,$2)
				UNION ALL
				SELECT group_grant.role, false FROM panorama_view_group_grants group_grant
				JOIN tenant_permission_groups g ON (g.tenant_id,g.id) = (group_grant.tenant_id,group_grant.group_id)
				JOIN tenant_permission_group_effective_members roster
					ON (roster.tenant_id,roster.group_id,roster.member_id) = (g.tenant_id,g.id,$2)
				WHERE (group_grant.tenant_id,group_grant.view_id) = (v.tenant_id,v.id)
				AND g.active AND permission_group_space_allows(g.tenant_id,g.space_id,NULL,v.space_id,$2)
			) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
		) view_grant ON v.visibility = 'shared'`

	sqlPanoramaMemberVisibility = `v.deleted_at IS NULL AND ((v.visibility='private' AND v.created_by_member_id=$2)
		OR (v.visibility='shared' AND (m.role='admin' OR v.access_mode='space' OR view_grant.role IS NOT NULL)))`

	sqlMetricBoardMemberJoins = `
		LEFT JOIN search_projects scope ON (scope.tenant_id,scope.id,scope.space_id)=(b.tenant_id,b.project_id,b.space_id)
		LEFT JOIN active_spaces space ON b.project_id IS NULL AND (space.tenant_id,space.id)=(b.tenant_id,b.space_id)
		LEFT JOIN space_effective_members member ON (member.tenant_id,member.space_id,member.member_id)=(space.tenant_id,space.id,$2)
		LEFT JOIN LATERAL (
			SELECT candidate.role,candidate.is_direct FROM (
				SELECT grant_row.role,true AS is_direct FROM metric_board_member_grants grant_row
				WHERE (grant_row.tenant_id,grant_row.board_id,grant_row.member_id)=(b.tenant_id,b.id,$2)
				UNION ALL
				SELECT grant_row.role,false FROM metric_board_group_grants grant_row
				JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(grant_row.tenant_id,grant_row.group_id)
				JOIN tenant_permission_group_effective_members roster ON (roster.tenant_id,roster.group_id,roster.member_id)=(g.tenant_id,g.id,$2)
				WHERE (grant_row.tenant_id,grant_row.board_id)=(b.tenant_id,b.id) AND g.active
				AND permission_group_space_allows(g.tenant_id,g.space_id,b.project_id,CASE WHEN b.project_id IS NULL THEN b.space_id END,$2)
			) candidate ORDER BY (candidate.role='collaborator') DESC,candidate.is_direct DESC LIMIT 1
		) board_grant ON $2<>''`

	sqlMetricBoardMemberVisibility = `b.deleted_at IS NULL
		AND (b.access_mode<>'restricted' OR (COALESCE(scope.admin,member.role='admin',false))::boolean OR board_grant.role IS NOT NULL)
		AND ($2<>'' OR b.access_mode='project')`

	// Visible rows CTE wrapper & catalog timed/page footers.
	sqlCatalogVisiblePrefix = `, visible_search_fragments(object_kind,object_id,project_id,space_id,owner_kind,owner_id,title,type_id,status,status_category,
			archived,created_at,updated_at,fragment_kind,fragment_id,score,direct,document_project_id) AS (`

	sqlCatalogTimedObjects = `), ` + `search_objects AS (
		SELECT fragment.*,true AS title_matched,false AS description_matched,false AS comment_matched
		FROM visible_search_fragments fragment
	), search_timed_objects AS (
		SELECT item.*,item.updated_at AS visible_updated_at FROM search_objects item
	)`

	sqlPageSelectCatalogSearch = `, search_page AS (
			SELECT * FROM search_timed_objects
			WHERE (NOT $10::boolean OR (score,visible_updated_at,object_kind COLLATE "C",project_id COLLATE "C",object_id COLLATE "C") <
				($11::int,$12::timestamptz,$13::text,$14::text,$15::text))
			ORDER BY ` + sqlSearchPageOrder + ` LIMIT $9::int
		)
		SELECT (SELECT count(*)::int FROM (SELECT 1 FROM search_timed_objects LIMIT 1001) visible_total), ` + sqlPageFooterBody

	// Concrete catalog visible-row selects.
	sqlVisibleProjectsBase = `SELECT hit.object_kind,hit.object_id,p.id,p.space_id,''::text,''::text,p.name,
			''::text,''::text,''::text,false,COALESCE(p.created_at,'epoch'::timestamptz),
			COALESCE(p.search_metadata_changed_at,COALESCE(p.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=(scope.tenant_id,scope.id)
		WHERE hit.object_kind='project' AND hit.object_id=p.id AND hit.fragment_kind='title'`

	sqlVisibleProjectViewsHead = `SELECT hit.object_kind,hit.object_id,scope.id,scope.space_id,'project'::text,scope.id::text,project_views.settings->>'name',
			''::text,''::text,''::text,false,COALESCE(project_views.created_at,'epoch'::timestamptz),
			COALESCE(project_views.search_metadata_changed_at,COALESCE(project_views.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
		JOIN project_views ON (project_views.tenant_id,project_views.project_id,project_views.id)=(scope.tenant_id,scope.id,hit.object_id)`

	sqlVisiblePanoramaViewsBase = `SELECT hit.object_kind,hit.object_id,''::text,v.space_id,'space'::text,v.space_id::text,v.settings->>'name',
			''::text,''::text,''::text,false,COALESCE(v.created_at,'epoch'::timestamptz),
			COALESCE(v.search_metadata_changed_at,COALESCE(v.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN panorama_views v ON (v.tenant_id,v.id)=(hit.tenant_id,hit.object_id)` + sqlPanoramaMemberJoins + `
		WHERE hit.object_kind='view' AND hit.project_id IS NULL AND ` + sqlPanoramaMemberVisibility + ` AND hit.fragment_kind='title'`

	sqlVisibleProjectViewChartsHead = `SELECT hit.object_kind,hit.object_id,scope.id,scope.space_id,'project_view'::text,project_views.id::text,chart.name,
			''::text,''::text,''::text,false,COALESCE(chart.created_at,'epoch'::timestamptz),
			COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
		JOIN metric_charts chart ON chart.tenant_id=scope.tenant_id AND chart.project_id=scope.id
			AND chart.id=` + sqlCatalogUUIDChart + `
			AND chart.owner_kind='project_view' AND chart.deleted_at IS NULL
		JOIN project_views ON (project_views.tenant_id,project_views.project_id,project_views.id)
			=(chart.tenant_id,chart.project_id,chart.project_view_id)`

	sqlVisibleMetricBoardsMemberHead = `SELECT hit.object_kind,hit.object_id,COALESCE(b.project_id,''),b.space_id,
			(CASE WHEN b.project_id IS NULL THEN 'space' ELSE 'project' END)::text,
			(COALESCE(b.project_id,b.space_id))::text,b.name,
			''::text,''::text,''::text,false,COALESCE(b.created_at,'epoch'::timestamptz),
			COALESCE(b.search_metadata_changed_at,COALESCE(b.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN metric_boards b ON b.tenant_id=hit.tenant_id AND b.id=` + sqlCatalogUUIDDashboard + `
			AND b.project_id IS NOT DISTINCT FROM hit.project_id` + sqlMetricBoardMemberJoins + `
		WHERE hit.object_kind='dashboard' AND `

	sqlVisibleMetricBoardChartsMemberHead = `SELECT hit.object_kind,hit.object_id,COALESCE(b.project_id,''),b.space_id,'metric_board'::text,b.id::text,chart.name,
			''::text,''::text,''::text,false,COALESCE(chart.created_at,'epoch'::timestamptz),
			COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN metric_charts chart ON chart.tenant_id=hit.tenant_id
			AND chart.id=` + sqlCatalogUUIDChart + `
			AND chart.owner_kind='metric_board' AND chart.deleted_at IS NULL
		JOIN metric_boards b ON (b.tenant_id,b.id)=(chart.tenant_id,chart.metric_board_id)` + sqlMetricBoardMemberJoins + `
		WHERE hit.object_kind='chart' AND hit.project_id IS NULL AND `

	sqlVisiblePanoramaChartsMemberBase = `SELECT hit.object_kind,hit.object_id,''::text,v.space_id,'panorama_view'::text,v.id::text,chart.name,
			''::text,''::text,''::text,false,COALESCE(chart.created_at,'epoch'::timestamptz),
			COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN metric_charts chart ON chart.tenant_id=hit.tenant_id
			AND chart.id=` + sqlCatalogUUIDChart + `
			AND chart.owner_kind='panorama_view' AND chart.deleted_at IS NULL
		JOIN panorama_views v ON (v.tenant_id,v.id)=(chart.tenant_id,chart.panorama_view_id)` + sqlPanoramaMemberJoins + `
		WHERE hit.object_kind='chart' AND hit.project_id IS NULL AND ` + sqlPanoramaMemberVisibility + ` AND hit.fragment_kind='title'`

	sqlVisibleMetricBoardsAppBase = `SELECT hit.object_kind,hit.object_id,COALESCE(b.project_id,''),b.space_id,
			(CASE WHEN b.project_id IS NULL THEN 'space' ELSE 'project' END)::text,
			(COALESCE(b.project_id,b.space_id))::text,b.name,
			''::text,''::text,''::text,false,COALESCE(b.created_at,'epoch'::timestamptz),
			COALESCE(b.search_metadata_changed_at,COALESCE(b.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN metric_boards b ON b.tenant_id=hit.tenant_id AND b.id=` + sqlCatalogUUIDDashboard + `
			AND b.project_id IS NOT DISTINCT FROM hit.project_id
		JOIN search_projects scope ON (scope.tenant_id,scope.id,scope.space_id)=(b.tenant_id,b.project_id,b.space_id)
		WHERE hit.object_kind='dashboard' AND b.deleted_at IS NULL AND b.access_mode='project' AND hit.fragment_kind='title'`

	sqlVisibleMetricBoardChartsAppBase = `SELECT hit.object_kind,hit.object_id,COALESCE(b.project_id,''),b.space_id,'metric_board'::text,b.id::text,chart.name,
			''::text,''::text,''::text,false,COALESCE(chart.created_at,'epoch'::timestamptz),
			COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN metric_charts chart ON chart.tenant_id=hit.tenant_id
			AND chart.id=` + sqlCatalogUUIDChart + `
			AND chart.owner_kind='metric_board' AND chart.deleted_at IS NULL
		JOIN metric_boards b ON (b.tenant_id,b.id)=(chart.tenant_id,chart.metric_board_id)
		JOIN search_projects scope ON (scope.tenant_id,scope.id,scope.space_id)=(b.tenant_id,b.project_id,b.space_id)
		WHERE hit.object_kind='chart' AND hit.project_id IS NULL AND b.deleted_at IS NULL AND b.access_mode='project' AND hit.fragment_kind='title'`

	sqlVisiblePanoramaChartsAppBase = `SELECT hit.object_kind,hit.object_id,''::text,v.space_id,'panorama_view'::text,v.id::text,chart.name,
			''::text,''::text,''::text,false,COALESCE(chart.created_at,'epoch'::timestamptz),
			COALESCE(chart.search_metadata_changed_at,COALESCE(chart.created_at,'epoch'::timestamptz)),
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit
		JOIN metric_charts chart ON chart.tenant_id=hit.tenant_id
			AND chart.id=` + sqlCatalogUUIDChart + `
			AND chart.owner_kind='panorama_view' AND chart.deleted_at IS NULL
		JOIN panorama_views v ON (v.tenant_id,v.id)=(chart.tenant_id,chart.panorama_view_id)
		JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
		WHERE hit.object_kind='chart' AND hit.project_id IS NULL AND ` + sqlAppPanoramaChartVisibility + ` AND hit.fragment_kind='title'`
)

func execCatalogSearch(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	category string, input searchquery.GlobalSearchInput, position searchPosition,
	mode searchMatchMode, pinyin string, suggest bool,
) (int, []byte, error) {
	exact := input.Query
	escaped := searchLikeEscaper.Replace(exact)
	prefix := escaped + "%"
	contains := "%" + escaped + "%"
	pinyinPattern := "%" + pinyin + "%"

	if suggest {
		switch category {
		case SearchProjects:
			return execProjectSuggest(ctx, tx, subject, application, mode, exact, prefix, contains, pinyinPattern, input.Limit)
		case SearchViews:
			return execViewSuggestMember(ctx, tx, subject, mode, exact, prefix, contains, pinyinPattern, input.Limit)
		case SearchCharts:
			return execChartSuggest(ctx, tx, subject, application, mode, exact, prefix, contains, pinyinPattern, input.Limit)
		}
		return 0, []byte("[]"), nil
	}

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
		input.Limit + 1,
		position.Score != 0,
		position.Score,
		position.UpdatedAt,
		position.Kind,
		position.ProjectID,
		position.ID,
	}
	switch category {
	case SearchProjects:
		return execProjectSearch(ctx, tx, application, mode, base, exact, prefix, contains, pinyinPattern)
	case SearchViews:
		return execViewSearchMember(ctx, tx, mode, base, exact, prefix, contains, pinyinPattern)
	case SearchCharts:
		return execChartSearch(ctx, tx, application, mode, base, exact, prefix, contains, pinyinPattern)
	}
	return 0, []byte("[]"), nil
}

func execProjectSuggest(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	mode searchMatchMode, exact, prefix, contains, pinyinPattern string, limit int,
) (int, []byte, error) {
	const tail = sqlCatalogVisiblePrefix + sqlVisibleProjectsBase + sqlCatalogTimedObjects + sqlPageSelectSuggest
	var total int
	var raw []byte
	var err error
	if application {
		switch mode {
		case matchLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlProjectFragmentsSuggestLen2+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact).Scan(&total, &raw)
		case matchLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlProjectFragmentsSuggestLen1+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix).Scan(&total, &raw)
		case matchContainsPinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlProjectFragmentsSuggestContainsPinyin+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlProjectFragmentsSuggestContains+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix, contains).Scan(&total, &raw)
		}
		return total, raw, err
	}
	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlProjectFragmentsSuggestLen2+tail,
			subject.TenantID(), subject.MemberID(), limit, exact).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlProjectFragmentsSuggestLen1+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlProjectFragmentsSuggestContainsPinyin+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlProjectFragmentsSuggestContains+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix, contains).Scan(&total, &raw)
	}
	return total, raw, err
}

func execProjectSearch(
	ctx context.Context, tx *sql.Tx, application bool, mode searchMatchMode,
	base []any, exact, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	const tail = sqlCatalogVisiblePrefix + sqlVisibleProjectsBase + sqlDateFilterP + sqlCatalogTimedObjects + sqlPageSelectCatalogSearch
	var total int
	var raw []byte
	var err error
	if application {
		switch mode {
		case matchLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlProjectFragmentsSearchLen2+tail,
				append(base, exact)...).Scan(&total, &raw)
		case matchLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlProjectFragmentsSearchLen1+tail,
				append(base, exact, prefix)...).Scan(&total, &raw)
		case matchContainsPinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlProjectFragmentsSearchContainsPinyin+tail,
				append(base, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlProjectFragmentsSearchContains+tail,
				append(base, exact, prefix, contains)...).Scan(&total, &raw)
		}
		return total, raw, err
	}
	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlProjectFragmentsSearchLen2+tail,
			append(base, exact)...).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlProjectFragmentsSearchLen1+tail,
			append(base, exact, prefix)...).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlProjectFragmentsSearchContainsPinyin+tail,
			append(base, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlProjectFragmentsSearchContains+tail,
			append(base, exact, prefix, contains)...).Scan(&total, &raw)
	}
	return total, raw, err
}

func execViewSuggestMember(
	ctx context.Context, tx *sql.Tx, subject authz.Subject,
	mode searchMatchMode, exact, prefix, contains, pinyinPattern string, limit int,
) (int, []byte, error) {
	viewGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
		authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
		authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	tail := sqlCatalogVisiblePrefix +
		sqlVisibleProjectViewsHead + sqlProjectViewGrantJoinPrefix + viewGroupGrant + sqlProjectViewGrantJoinSuffix +
		` WHERE hit.object_kind='view' AND ` + sqlSavedViewAccessibleAndTypePrefix + typeGroupGrant + sqlSavedViewAccessibleAndTypeSuffix +
		` AND hit.fragment_kind='title' UNION ALL ` +
		sqlVisiblePanoramaViewsBase +
		sqlCatalogTimedObjects + sqlPageSelectSuggest

	var total int
	var raw []byte
	var err error
	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlViewFragmentsSuggestLen2+tail,
			subject.TenantID(), subject.MemberID(), limit, exact).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlViewFragmentsSuggestLen1+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlViewFragmentsSuggestContainsPinyin+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlViewFragmentsSuggestContains+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix, contains).Scan(&total, &raw)
	}
	return total, raw, err
}

func execViewSearchMember(
	ctx context.Context, tx *sql.Tx, mode searchMatchMode,
	base []any, exact, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	viewGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
		authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
		authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	tail := sqlCatalogVisiblePrefix +
		sqlVisibleProjectViewsHead + sqlProjectViewGrantJoinPrefix + viewGroupGrant + sqlProjectViewGrantJoinSuffix +
		` WHERE hit.object_kind='view' AND ` + sqlSavedViewAccessibleAndTypePrefix + typeGroupGrant + sqlSavedViewAccessibleAndTypeSuffix +
		` AND hit.fragment_kind='title'` + sqlDateFilterProjectViews +
		` UNION ALL ` +
		sqlVisiblePanoramaViewsBase + ` AND $3::text[] IS NULL AND ($4::text[] IS NULL OR v.space_id=ANY($4::text[]))` + sqlDateFilterV +
		sqlCatalogTimedObjects + sqlPageSelectCatalogSearch

	var total int
	var raw []byte
	var err error
	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlViewFragmentsSearchLen2+tail,
			append(base, exact)...).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlViewFragmentsSearchLen1+tail,
			append(base, exact, prefix)...).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlViewFragmentsSearchContainsPinyin+tail,
			append(base, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlViewFragmentsSearchContains+tail,
			append(base, exact, prefix, contains)...).Scan(&total, &raw)
	}
	return total, raw, err
}

func execChartSuggest(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	mode searchMatchMode, exact, prefix, contains, pinyinPattern string, limit int,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		const tail = sqlCatalogVisiblePrefix +
			sqlVisibleProjectViewChartsHead + ` WHERE hit.object_kind='chart' AND ` + sqlAppProjectViewVisibility + ` AND hit.fragment_kind='title'` +
			` UNION ALL ` + sqlVisibleMetricBoardsAppBase +
			` UNION ALL ` + sqlVisibleMetricBoardChartsAppBase +
			` UNION ALL ` + sqlVisiblePanoramaChartsAppBase +
			sqlCatalogTimedObjects + sqlPageSelectSuggest
		switch mode {
		case matchLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlChartFragmentsSuggestLen2+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact).Scan(&total, &raw)
		case matchLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlChartFragmentsSuggestLen1+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix).Scan(&total, &raw)
		case matchContainsPinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlChartFragmentsSuggestContainsPinyin+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlChartFragmentsSuggestContains+tail,
				subject.TenantID(), subject.InstallationID(), limit, exact, prefix, contains).Scan(&total, &raw)
		}
		return total, raw, err
	}

	viewGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
		authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
		authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	tail := sqlCatalogVisiblePrefix +
		sqlVisibleProjectViewChartsHead + sqlProjectViewGrantJoinPrefix + viewGroupGrant + sqlProjectViewGrantJoinSuffix +
		` WHERE hit.object_kind='chart' AND ` + sqlSavedViewAccessibleAndTypePrefix + typeGroupGrant + sqlSavedViewAccessibleAndTypeSuffix +
		` AND hit.fragment_kind='title'` +
		` UNION ALL ` + sqlVisibleMetricBoardsMemberHead + `(scope.id IS NOT NULL OR member.member_id IS NOT NULL) AND ` + sqlMetricBoardMemberVisibility + ` AND hit.fragment_kind='title'` +
		` UNION ALL ` + sqlVisibleMetricBoardChartsMemberHead + `(scope.id IS NOT NULL OR member.member_id IS NOT NULL) AND ` + sqlMetricBoardMemberVisibility + ` AND hit.fragment_kind='title'` +
		` UNION ALL ` + sqlVisiblePanoramaChartsMemberBase +
		sqlCatalogTimedObjects + sqlPageSelectSuggest

	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlChartFragmentsSuggestLen2+tail,
			subject.TenantID(), subject.MemberID(), limit, exact).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlChartFragmentsSuggestLen1+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlChartFragmentsSuggestContainsPinyin+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix, contains, pinyinPattern).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlChartFragmentsSuggestContains+tail,
			subject.TenantID(), subject.MemberID(), limit, exact, prefix, contains).Scan(&total, &raw)
	}
	return total, raw, err
}

func execChartSearch(
	ctx context.Context, tx *sql.Tx, application bool, mode searchMatchMode,
	base []any, exact, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		const tail = sqlCatalogVisiblePrefix +
			sqlVisibleProjectViewChartsHead + ` WHERE hit.object_kind='chart' AND ` + sqlAppProjectViewVisibility + ` AND hit.fragment_kind='title'` + sqlDateFilterChart +
			` UNION ALL ` + sqlVisibleMetricBoardsAppBase + ` AND ($4::text[] IS NULL OR b.space_id=ANY($4::text[]))` + sqlDateFilterB +
			` UNION ALL ` + sqlVisibleMetricBoardChartsAppBase + ` AND ($4::text[] IS NULL OR b.space_id=ANY($4::text[]))` + sqlDateFilterChart +
			` UNION ALL ` + sqlVisiblePanoramaChartsAppBase + ` AND $3::text[] IS NULL AND ($4::text[] IS NULL OR v.space_id=ANY($4::text[]))` + sqlDateFilterChart +
			sqlCatalogTimedObjects + sqlPageSelectCatalogSearch
		switch mode {
		case matchLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlChartFragmentsSearchLen2+tail,
				append(base, exact)...).Scan(&total, &raw)
		case matchLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlChartFragmentsSearchLen1+tail,
				append(base, exact, prefix)...).Scan(&total, &raw)
		case matchContainsPinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlChartFragmentsSearchContainsPinyin+tail,
				append(base, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlChartFragmentsSearchContains+tail,
				append(base, exact, prefix, contains)...).Scan(&total, &raw)
		}
		return total, raw, err
	}

	viewGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
		authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
		authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	tail := sqlCatalogVisiblePrefix +
		sqlVisibleProjectViewChartsHead + sqlProjectViewGrantJoinPrefix + viewGroupGrant + sqlProjectViewGrantJoinSuffix +
		` WHERE hit.object_kind='chart' AND ` + sqlSavedViewAccessibleAndTypePrefix + typeGroupGrant + sqlSavedViewAccessibleAndTypeSuffix +
		` AND hit.fragment_kind='title'` + sqlDateFilterChart +
		` UNION ALL ` + sqlVisibleMetricBoardsMemberHead + `(scope.id IS NOT NULL OR ($3::text[] IS NULL AND member.member_id IS NOT NULL)) AND ` + sqlMetricBoardMemberVisibility +
		` AND ($4::text[] IS NULL OR b.space_id=ANY($4::text[])) AND hit.fragment_kind='title'` + sqlDateFilterB +
		` UNION ALL ` + sqlVisibleMetricBoardChartsMemberHead + `(scope.id IS NOT NULL OR ($3::text[] IS NULL AND member.member_id IS NOT NULL)) AND ` + sqlMetricBoardMemberVisibility +
		` AND ($4::text[] IS NULL OR b.space_id=ANY($4::text[])) AND hit.fragment_kind='title'` + sqlDateFilterChart +
		` UNION ALL ` + sqlVisiblePanoramaChartsMemberBase + ` AND $3::text[] IS NULL AND ($4::text[] IS NULL OR v.space_id=ANY($4::text[]))` + sqlDateFilterChart +
		sqlCatalogTimedObjects + sqlPageSelectCatalogSearch

	switch mode {
	case matchLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlChartFragmentsSearchLen2+tail,
			append(base, exact)...).Scan(&total, &raw)
	case matchLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlChartFragmentsSearchLen1+tail,
			append(base, exact, prefix)...).Scan(&total, &raw)
	case matchContainsPinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlChartFragmentsSearchContainsPinyin+tail,
			append(base, exact, prefix, contains, pinyinPattern)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlChartFragmentsSearchContains+tail,
			append(base, exact, prefix, contains)...).Scan(&total, &raw)
	}
	return total, raw, err
}
