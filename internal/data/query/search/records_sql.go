package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/searchtext"
)

const (
	sqlSearchableField = `(field.kind IN ('text','rich_text') AND jsonb_typeof(r.attributes->field.id)='string'
		OR field.kind='attachment' AND jsonb_typeof(r.attributes->field.id)='array')`

	sqlSearchPageOrder   = `score DESC,visible_updated_at DESC,object_kind COLLATE "C" DESC,project_id COLLATE "C" DESC,object_id COLLATE "C" DESC`
	sqlSearchPageColumns = `project_id,object_kind,object_id`

	// Materializing search_projects (typically <= 200 rows) prevents PostgreSQL
	// from unfolding active_projects (projects JOIN spaces) into 25k+ nested-loop
	// index probes on projects_pkey and spaces_pkey under dense work-item queries.
	sqlScopesMemberFiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
		FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
		WHERE member.tenant_id=$1 AND member.member_id=$2
	),
	search_projects AS MATERIALIZED (
		SELECT * FROM search_authorized_projects
		WHERE ($3::text[] IS NULL OR id=ANY($3::text[]))
			AND ($4::text[] IS NULL OR space_id=ANY($4::text[]))
	)`

	sqlScopesAppFiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,false AS admin
		FROM application_project_grants grant_row JOIN active_projects p ON (p.tenant_id,p.id)=(grant_row.tenant_id,grant_row.project_id)
		WHERE grant_row.tenant_id=$1 AND grant_row.installation_id=$2
	),
	search_projects AS MATERIALIZED (
		SELECT * FROM search_authorized_projects
		WHERE ($3::text[] IS NULL OR id=ANY($3::text[]))
			AND ($4::text[] IS NULL OR space_id=ANY($4::text[]))
	)`

	sqlScopesMemberUnfiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,member.role='admin' AS admin
		FROM project_members member JOIN active_projects p ON (p.tenant_id,p.id)=(member.tenant_id,member.project_id)
		WHERE member.tenant_id=$1 AND member.member_id=$2
	),
	search_projects AS MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true)`

	sqlScopesAppUnfiltered = `WITH search_authorized_projects AS NOT MATERIALIZED (
		SELECT p.tenant_id,p.id,p.space_id,false AS admin
		FROM application_project_grants grant_row JOIN active_projects p ON (p.tenant_id,p.id)=(grant_row.tenant_id,grant_row.project_id)
		WHERE grant_row.tenant_id=$1 AND grant_row.installation_id=$2
	),
	search_projects AS MATERIALIZED (SELECT * FROM search_authorized_projects WHERE true)`

	// =========================================================================
	// Suggest (title-only, limit <= 5, no count, no cursor)
	// Base params: $1=tenant, $2=actor, $3=limit
	// Per-project batched records + UNION ALL record_field_clocks (at most 100-200
	// project loops instead of 25k+ per-row nested loops), with exact FieldReadable
	// clock evaluation BEFORE ORDER BY ... LIMIT whenever max(clock.changed_at) > base.
	// =========================================================================

	sqlSuggestTierLen2 = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$5) AS exact_ids
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title'
			AND left(sd.content,2)=$5 AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSuggestTierLen1 = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$5) AS exact_ids
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title'
			AND left(sd.content,2) LIKE $6 ESCAPE '!' AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSuggestTierPrefix = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$7) AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($5::text[])
			AND sd.fragment_kind='title' AND left(sd.content,2)=$6 AND sd.content LIKE $8 ESCAPE '!'
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSuggestTierContains = `, grouped_hits AS (
		SELECT sd.project_id,3 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($5::text[])
			AND sd.fragment_kind='title' AND sd.content LIKE $7 ESCAPE '!' AND NOT (sd.content LIKE $6 ESCAPE '!')
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSuggestTierPinyin = `, grouped_hits AS (
		SELECT sd.project_id,2 AS base_score,false AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($5::text[])
			AND sd.fragment_kind='title' AND (sd.pinyin LIKE $7 OR sd.initials LIKE $7)
			AND NOT (sd.content LIKE $6 ESCAPE '!') AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSuggestBatchPrefix = `, project_hits AS MATERIALIZED (
		SELECT scope.tenant_id,gh.project_id,scope.space_id,scope.admin,
			gh.base_score,gh.direct,gh.record_ids,gh.exact_ids
		FROM grouped_hits gh
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=($1,gh.project_id)
	),
	visible_records AS (
		SELECT rec.tenant_id,rec.project_id,rec.space_id,rec.admin,rec.id,rec.type_id,
			rec.score,rec.direct,rec.base_updated_at,rec.max_clock_at
		FROM project_hits ph
		JOIN LATERAL (
			WITH proj_types AS MATERIALIZED (
				SELECT et.id,et.visibility,et.read_group_ids,et.visibility_rules
				FROM entity_types et
				WHERE et.tenant_id=$1 AND et.project_id=ph.project_id
			),
			proj_flows AS MATERIALIZED (
				SELECT flow.config_revision,flow.type_id,flow.flow_key,
					COALESCE((
						SELECT array_agg(s.id)
						FROM (
							SELECT DISTINCT ON (e.item->>'id') e.item->>'id' AS id,COALESCE(e.item->>'category','') AS cat
							FROM jsonb_array_elements(COALESCE(flow.snapshot->'statuses','[]'::jsonb)) WITH ORDINALITY AS e(item,ord)
							WHERE e.item->>'id' IS NOT NULL
							ORDER BY e.item->>'id',e.ord
						) s
						WHERE s.cat='done'
					),ARRAY[]::text[]) AS done_statuses
				FROM project_record_flows flow
				WHERE flow.tenant_id=$1 AND flow.project_id=ph.project_id
			)
			SELECT ph.tenant_id,ph.project_id,ph.space_id,ph.admin,merged.id,
				max(merged.type_id) AS type_id,
				max(merged.score) AS score,
				ph.direct,
				max(merged.base_updated_at) AS base_updated_at,
				max(merged.clock_at) AS max_clock_at
			FROM (
				SELECT r.id,r.type_id,
					CASE WHEN ph.exact_ids IS NOT NULL AND r.id=ANY(ph.exact_ids) THEN ph.base_score+1 ELSE ph.base_score END AS score,
					GREATEST(r.created_at,r.record_header_changed_at) AS base_updated_at,
					NULL::timestamptz AS clock_at
				FROM records r
				LEFT JOIN proj_types visible_type ON visible_type.id=r.type_id
				JOIN proj_flows flow ON (flow.config_revision,flow.type_id,flow.flow_key)
					=(r.flow_config_revision,r.type_id,r.flow_key)
				WHERE r.tenant_id=$1 AND r.project_id=ph.project_id AND r.id=ANY(ph.record_ids)
					AND r.deleted_at IS NULL AND r.archived_at IS NULL
				AND ($4::text='' OR NOT EXISTS (
					SELECT 1 FROM project_record_number_series series
					WHERE (series.tenant_id,series.project_id,series.id)=(r.tenant_id,r.project_id,r.number_series_id)
						AND series.prefix || '-' || r.record_number::text LIKE $4))
					AND (ph.admin OR (visible_type.id IS NOT NULL AND `

	sqlSuggestBatchMid = `)) AND NOT (r.status=ANY(flow.done_statuses))
				UNION ALL
				SELECT clock.record_id AS id,NULL::text AS type_id,NULL::int AS score,
					NULL::timestamptz AS base_updated_at,max(clock.changed_at) AS clock_at
				FROM record_field_clocks clock
				WHERE clock.tenant_id=$1 AND clock.project_id=ph.project_id AND clock.record_id=ANY(ph.record_ids)
				GROUP BY clock.record_id
			) merged
			GROUP BY merged.id
			HAVING max(merged.score) IS NOT NULL
		) rec ON true
	),
	search_page AS (
		SELECT 'work_item'::text AS object_kind,rec.id::text AS object_id,rec.id AS record_id,
			rec.project_id,rec.space_id,rec.admin,'title'::text AS fragment_kind,''::text AS fragment_id,
			rec.score,rec.direct,
			CASE WHEN rec.max_clock_at > rec.base_updated_at THEN
				GREATEST(rec.base_updated_at,(
					SELECT max(clock.changed_at)
					FROM record_field_clocks clock
					WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
						AND clock.changed_at > rec.base_updated_at
						AND EXISTS (
							SELECT 1 FROM field_defs field
							WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
								=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	sqlSuggestFooter = `
						)
				))
			ELSE rec.base_updated_at END AS visible_updated_at
		FROM visible_records rec
		ORDER BY rec.score DESC,visible_updated_at DESC,
			rec.project_id COLLATE "C" DESC,rec.id::text COLLATE "C" DESC
		LIMIT $3::int
	)
	SELECT COALESCE(jsonb_agg(jsonb_build_object(
		'kind',page.object_kind,'id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
		'ownerKind','','ownerId','','title',detail.title,'typeId',detail.type_id,'status',detail.status,
		'statusCategory',detail.status_category,'archived',detail.archived,'createdAt',detail.created_at,
		'updatedAt',page.visible_updated_at,'score',page.score,'direct',page.direct,'displayCode',detail.display_code,
		'titleMatched',true,'descriptionMatched',false,'commentMatched',false
	) ORDER BY page.score DESC,page.visible_updated_at DESC,page.object_kind COLLATE "C" DESC,
		page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
	FROM search_page page
	JOIN LATERAL (
		SELECT r.title,r.type_id,r.status,
			COALESCE((
				SELECT status.item->>'category'
				FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
					=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
					AND status.item->>'id'=r.status
				LIMIT 1
			),'') AS status_category,
			r.archived_at IS NOT NULL AS archived,r.created_at,` + sqlRecordDisplayCode + ` AS display_code
		FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		LIMIT 1
	) detail ON true`

	// =========================================================================
	// Search Page Queries (Disjoint Score Tiers: T1 [5,4], T2 [3], T3 [2], T4 [1])
	//
	// Base params $1..$21:
	//   $1=tenant, $2=actor, $3=projectIDs, $4=spaceIDs, $5=createdFrom, $6=createdTo,
	//   $7=updatedFrom, $8=updatedTo, $9=typeIDs, $10=creatorIDs, $11=participantIDs,
	//   $12=includeArchived, $13=includeCompleted, $14=pageLimit,
	//   $15=hasCursor, $16=cursorScore, $17=cursorUpdatedAt, $18=cursorKind, $19=cursorProjectID, $20=cursorID,
	//   $21=countCap, $22=pattern of the codes that the code tier returns ($4 in suggestions, $15 in counts)
	// =========================================================================

	sqlSearchTitleLen2 = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$23) AS exact_ids
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title'
			AND left(sd.content,2)=$23 AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleLen1 = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$23) AS exact_ids
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title'
			AND left(sd.content,2) LIKE $24 ESCAPE '!' AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleOnlyPrefix = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$25) AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND left(sd.content,2)=$24 AND sd.content LIKE $26 ESCAPE '!'
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleOnlyContains = `, grouped_hits AS (
		SELECT sd.project_id,3 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND sd.content LIKE $25 ESCAPE '!' AND NOT (sd.content LIKE $24 ESCAPE '!')
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleOnlyPinyin = `, grouped_hits AS (
		SELECT sd.project_id,2 AS base_score,false AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND (sd.pinyin LIKE $25 OR sd.initials LIKE $25)
			AND NOT (sd.content LIKE $24 ESCAPE '!') AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleMultiMemberPrefix = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$28) AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND left(sd.content,2)=$27 AND sd.content LIKE $29 ESCAPE '!'
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleMultiMemberContains = `, grouped_hits AS (
		SELECT sd.project_id,3 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND sd.content LIKE $26 ESCAPE '!' AND NOT (sd.content LIKE $27 ESCAPE '!')
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleMultiMemberPinyin = `, grouped_hits AS (
		SELECT sd.project_id,2 AS base_score,false AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND (sd.pinyin LIKE $27 OR sd.initials LIKE $27)
			AND NOT (sd.content LIKE $26 ESCAPE '!') AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleMultiAppPrefix = `, grouped_hits AS (
		SELECT sd.project_id,4 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			array_agg(sd.object_id::uuid) FILTER (WHERE sd.content=$27) AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND left(sd.content,2)=$26 AND sd.content LIKE $28 ESCAPE '!'
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleMultiAppContains = `, grouped_hits AS (
		SELECT sd.project_id,3 AS base_score,true AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND sd.content LIKE $25 ESCAPE '!' AND NOT (sd.content LIKE $26 ESCAPE '!')
			AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleMultiAppPinyin = `, grouped_hits AS (
		SELECT sd.project_id,2 AS base_score,false AS direct,
			array_agg(sd.object_id::uuid) AS record_ids,
			NULL::uuid[] AS exact_ids
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind='title' AND (sd.pinyin LIKE $26 OR sd.initials LIKE $26)
			AND NOT (sd.content LIKE $25 ESCAPE '!') AND pg_input_is_valid(sd.object_id,'uuid')
		GROUP BY sd.project_id
	)`

	sqlSearchTitleBatchPrefix = `, project_hits AS MATERIALIZED (
		SELECT scope.tenant_id,gh.project_id,scope.space_id,scope.admin,
			gh.base_score,gh.direct,gh.record_ids,gh.exact_ids
		FROM grouped_hits gh
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=($1,gh.project_id)
	),
	visible_records AS (
		SELECT rec.tenant_id,rec.project_id,rec.space_id,rec.admin,rec.id,rec.type_id,
			rec.score,rec.direct,rec.base_updated_at,rec.max_clock_at
		FROM project_hits ph
		JOIN LATERAL (
			WITH proj_types AS MATERIALIZED (
				SELECT et.id,et.visibility,et.read_group_ids,et.visibility_rules
				FROM entity_types et
				WHERE et.tenant_id=$1 AND et.project_id=ph.project_id
			),
			proj_flows AS MATERIALIZED (
				SELECT flow.config_revision,flow.type_id,flow.flow_key,
					COALESCE((
						SELECT array_agg(s.id)
						FROM (
							SELECT DISTINCT ON (e.item->>'id') e.item->>'id' AS id,COALESCE(e.item->>'category','') AS cat
							FROM jsonb_array_elements(COALESCE(flow.snapshot->'statuses','[]'::jsonb)) WITH ORDINALITY AS e(item,ord)
							WHERE e.item->>'id' IS NOT NULL
							ORDER BY e.item->>'id',e.ord
						) s
						WHERE s.cat='done'
					),ARRAY[]::text[]) AS done_statuses
				FROM project_record_flows flow
				WHERE flow.tenant_id=$1 AND flow.project_id=ph.project_id
			)
			SELECT ph.tenant_id,ph.project_id,ph.space_id,ph.admin,merged.id,
				max(merged.type_id) AS type_id,
				max(merged.score) AS score,
				ph.direct,
				max(merged.base_updated_at) AS base_updated_at,
				max(merged.clock_at) AS max_clock_at
			FROM (
				SELECT r.id,r.type_id,
					CASE WHEN ph.exact_ids IS NOT NULL AND r.id=ANY(ph.exact_ids) THEN ph.base_score+1 ELSE ph.base_score END AS score,
					GREATEST(r.created_at,r.record_header_changed_at) AS base_updated_at,
					NULL::timestamptz AS clock_at
				FROM records r
				LEFT JOIN proj_types visible_type ON visible_type.id=r.type_id
				JOIN proj_flows flow ON (flow.config_revision,flow.type_id,flow.flow_key)
					=(r.flow_config_revision,r.type_id,r.flow_key)
				WHERE r.tenant_id=$1 AND r.project_id=ph.project_id AND r.id=ANY(ph.record_ids)
					AND r.deleted_at IS NULL
				AND ($22::text='' OR NOT EXISTS (
					SELECT 1 FROM project_record_number_series series
					WHERE (series.tenant_id,series.project_id,series.id)=(r.tenant_id,r.project_id,r.number_series_id)
						AND series.prefix || '-' || r.record_number::text LIKE $22))
					AND ($5::timestamptz IS NULL OR r.created_at>=$5::timestamptz)
					AND ($6::timestamptz IS NULL OR r.created_at<=$6::timestamptz)
					AND ($9::text[] IS NULL OR r.type_id=ANY($9::text[]))
					AND ($10::text[] IS NULL OR r.created_by_member_id=ANY($10::text[]))
					AND ($12::boolean OR r.archived_at IS NULL)
					AND (ph.admin OR (visible_type.id IS NOT NULL AND `

	// Streaming title-tier page (no updatedFrom/updatedTo and no cursor):
	// streams directly into Top-N heapsort (LIMIT $14) with zero 24k-row CTE materialization.
	sqlSearchTitleStreamMid = `))
					AND ($11::text[] IS NULL OR EXISTS (
						SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
						WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
					))
					AND ($13::boolean OR NOT (r.status=ANY(flow.done_statuses)))
				UNION ALL
				SELECT clock.record_id AS id,NULL::text AS type_id,NULL::int AS score,
					NULL::timestamptz AS base_updated_at,max(clock.changed_at) AS clock_at
				FROM record_field_clocks clock
				WHERE clock.tenant_id=$1 AND clock.project_id=ph.project_id AND clock.record_id=ANY(ph.record_ids)
				GROUP BY clock.record_id
			) merged
			GROUP BY merged.id
			HAVING max(merged.score) IS NOT NULL
		) rec ON true
		WHERE ($7::timestamptz IS NULL OR true) AND ($8::timestamptz IS NULL OR true)
			AND ($15::boolean OR true) AND ($16::int IS NULL OR true) AND ($17::timestamptz IS NULL OR true)
			AND ($18::text IS NULL OR true) AND ($19::text IS NULL OR true) AND ($20::text IS NULL OR true)
			AND ($21::int IS NULL OR true)
	),
	search_page AS (
		SELECT 'work_item'::text AS object_kind,rec.id::text AS object_id,rec.id AS record_id,
			rec.project_id,rec.space_id,rec.admin,'title'::text AS fragment_kind,''::text AS fragment_id,
			rec.score,rec.direct,
			CASE WHEN rec.max_clock_at > rec.base_updated_at THEN
				GREATEST(rec.base_updated_at,(
					SELECT max(clock.changed_at)
					FROM record_field_clocks clock
					WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
						AND clock.changed_at > rec.base_updated_at
						AND EXISTS (
							SELECT 1 FROM field_defs field
							WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
								=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	sqlSearchTitleStreamSuffix = `
						)
				))
			ELSE rec.base_updated_at END AS visible_updated_at
		FROM visible_records rec
		ORDER BY rec.score DESC,visible_updated_at DESC,
			rec.project_id COLLATE "C" DESC,rec.id::text COLLATE "C" DESC
		LIMIT $14::int
	)`

	// Timed/cursor title-tier page: evaluates exact visible_updated_at once in tier_visible.
	sqlSearchTitleMatMid = `))
					AND ($11::text[] IS NULL OR EXISTS (
						SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
						WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
					))
					AND ($13::boolean OR NOT (r.status=ANY(flow.done_statuses)))
				UNION ALL
				SELECT clock.record_id AS id,NULL::text AS type_id,NULL::int AS score,
					NULL::timestamptz AS base_updated_at,max(clock.changed_at) AS clock_at
				FROM record_field_clocks clock
				WHERE clock.tenant_id=$1 AND clock.project_id=ph.project_id AND clock.record_id=ANY(ph.record_ids)
				GROUP BY clock.record_id
			) merged
			GROUP BY merged.id
			HAVING max(merged.score) IS NOT NULL
		) rec ON true
	),
	tier_timed AS NOT MATERIALIZED (
		SELECT 'work_item'::text AS object_kind,rec.id::text AS object_id,rec.id AS record_id,
			rec.project_id,rec.space_id,rec.admin,'title'::text AS fragment_kind,''::text AS fragment_id,
			rec.score,rec.direct,
			CASE WHEN rec.max_clock_at > rec.base_updated_at THEN
				GREATEST(rec.base_updated_at,(
					SELECT max(clock.changed_at)
					FROM record_field_clocks clock
					WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
						AND clock.changed_at > rec.base_updated_at
						AND EXISTS (
							SELECT 1 FROM field_defs field
							WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
								=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	sqlSearchTitleMatSuffix = `
						)
				))
			ELSE rec.base_updated_at END AS visible_updated_at
		FROM visible_records rec
	),
	tier_visible AS MATERIALIZED (
		SELECT * FROM tier_timed
		WHERE ($7::timestamptz IS NULL OR visible_updated_at>=$7::timestamptz)
			AND ($8::timestamptz IS NULL OR visible_updated_at<=$8::timestamptz)
	),
	search_page AS (
		SELECT * FROM tier_visible
		WHERE (NOT $15::boolean OR (score,visible_updated_at,object_kind COLLATE "C",project_id COLLATE "C",object_id COLLATE "C") <
			($16::int,$17::timestamptz,$18::text,$19::text,$20::text))
		ORDER BY ` + sqlSearchPageOrder + ` LIMIT $14::int
	)`

	// Stage-2 payload footers (stream returns -1 count sentinel; materialized returns exact capped count).
	sqlSearchTitleOnlyStreamFooter = `
	SELECT -1,
		COALESCE(jsonb_agg(jsonb_build_object(
			'kind',page.object_kind,'id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
			'ownerKind','','ownerId','','title',detail.title,'typeId',detail.type_id,'status',detail.status,
			'statusCategory',detail.status_category,'archived',detail.archived,'createdAt',detail.created_at,
			'updatedAt',page.visible_updated_at,'score',page.score,'direct',page.direct,'displayCode',detail.display_code,
			'titleMatched',true,'descriptionMatched',false,'commentMatched',false
		) ORDER BY page.score DESC,page.visible_updated_at DESC,page.object_kind COLLATE "C" DESC,
			page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
	FROM search_page page
	JOIN LATERAL (
		SELECT r.title,r.type_id,r.status,
			COALESCE((
				SELECT status.item->>'category'
				FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
					=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
					AND status.item->>'id'=r.status
				LIMIT 1
			),'') AS status_category,
			r.archived_at IS NOT NULL AS archived,r.created_at,` + sqlRecordDisplayCode + ` AS display_code
		FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		LIMIT 1
	) detail ON true`

	sqlSearchTitleOnlyMatFooter = `
	SELECT (SELECT count(*)::int FROM (SELECT 1 FROM tier_visible LIMIT $21::int) visible_total),
		COALESCE(jsonb_agg(jsonb_build_object(
			'kind',page.object_kind,'id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
			'ownerKind','','ownerId','','title',detail.title,'typeId',detail.type_id,'status',detail.status,
			'statusCategory',detail.status_category,'archived',detail.archived,'createdAt',detail.created_at,
			'updatedAt',page.visible_updated_at,'score',page.score,'direct',page.direct,'displayCode',detail.display_code,
			'titleMatched',true,'descriptionMatched',false,'commentMatched',false
		) ORDER BY page.score DESC,page.visible_updated_at DESC,page.object_kind COLLATE "C" DESC,
			page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
	FROM search_page page
	JOIN LATERAL (
		SELECT r.title,r.type_id,r.status,
			COALESCE((
				SELECT status.item->>'category'
				FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
					=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
					AND status.item->>'id'=r.status
				LIMIT 1
			),'') AS status_category,
			r.archived_at IS NOT NULL AS archived,r.created_at,` + sqlRecordDisplayCode + ` AS display_code
		FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		LIMIT 1
	) detail ON true`

	sqlSearchTitleMultiBody = `
		COALESCE(jsonb_agg(jsonb_build_object(
			'kind',page.object_kind,'id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
			'ownerKind','','ownerId','','title',detail.title,'typeId',detail.type_id,'status',detail.status,
			'statusCategory',detail.status_category,'archived',detail.archived,'createdAt',detail.created_at,
			'updatedAt',page.visible_updated_at,'score',page.score,'direct',page.direct,'displayCode',detail.display_code,
			'titleMatched',true,'descriptionMatched',detail.description_matched,'commentMatched',detail.comment_matched
		) ORDER BY page.score DESC,page.visible_updated_at DESC,page.object_kind COLLATE "C" DESC,
			page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
	FROM search_page page
	JOIN LATERAL (
		SELECT r.title,r.type_id,r.status,
			COALESCE((
				SELECT status.item->>'category'
				FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
					=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
					AND status.item->>'id'=r.status
				LIMIT 1
			),'') AS status_category,
			r.archived_at IS NOT NULL AS archived,r.created_at,` + sqlRecordDisplayCode + ` AS display_code,
			($24::boolean AND EXISTS (
				SELECT 1 FROM search_documents doc
				JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)
					=(r.tenant_id,r.project_id,r.type_id,doc.fragment_id)
				WHERE (doc.tenant_id,doc.project_id,doc.object_kind,doc.object_id,doc.fragment_kind)
					=($1,r.project_id,'work_item',page.object_id,'description')
					AND doc.content LIKE `

	sqlSearchTitleMultiStreamPrefix = ` SELECT -1,` + sqlSearchTitleMultiBody
	sqlSearchTitleMultiMatPrefix    = ` SELECT (SELECT count(*)::int FROM (SELECT 1 FROM tier_visible LIMIT $21::int) visible_total),` + sqlSearchTitleMultiBody

	sqlSearchTitleMultiMemberDescMid = `$26 ESCAPE '!'
					AND ` + sqlSearchableField + ` AND `

	sqlSearchTitleMultiMemberCommentSuffix = `
			)) AS description_matched,
			($25::boolean AND EXISTS (
				SELECT 1 FROM search_documents doc
				JOIN record_comments comment ON (comment.tenant_id,comment.project_id,comment.record_id)
					=(r.tenant_id,r.project_id,r.id)
					AND comment.id=CASE WHEN pg_input_is_valid(doc.fragment_id,'uuid') THEN doc.fragment_id::uuid END
					AND comment.deleted_at IS NULL
				WHERE (doc.tenant_id,doc.project_id,doc.object_kind,doc.object_id,doc.fragment_kind)
					=($1,r.project_id,'work_item',page.object_id,'comment')
					AND doc.content LIKE $26 ESCAPE '!'
			)) AS comment_matched
		FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		LIMIT 1
	) detail ON true`

	sqlSearchTitleMultiAppDescMid = `$25 ESCAPE '!'
					AND ` + sqlSearchableField + ` AND `

	sqlSearchTitleMultiAppSuffix = `
			)) AS description_matched,
			false AS comment_matched
		FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		LIMIT 1
	) detail ON true`

	// =========================================================================
	// Tier 4: Body-only (score=1: description and/or comment)
	// Member params: $23=proj, $24=bodyScopes, $25=allowDesc, $26=allowComment, $27=contains [, $28=pinyin]
	// App params:    $23=proj, $24=bodyScopes, $25=allowDesc, $26=contains [, $27=pinyin]
	// =========================================================================

	sqlSearchBodyMemberNoExcl = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			1 AS score,true AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind=ANY($24::text[]) AND sd.content LIKE $27 ESCAPE '!'
	)`

	sqlSearchBodyMemberExclTitle = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			1 AS score,true AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind=ANY($24::text[]) AND sd.content LIKE $27 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND td.content LIKE $27 ESCAPE '!'
			)
	)`

	sqlSearchBodyMemberExclTitlePinyin = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			1 AS score,true AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind=ANY($24::text[]) AND sd.content LIKE $27 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND (td.content LIKE $27 ESCAPE '!' OR td.pinyin LIKE $28 OR td.initials LIKE $28)
			)
	)`

	sqlSearchBodyAppNoExcl = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			1 AS score,true AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind=ANY($24::text[]) AND sd.content LIKE $26 ESCAPE '!'
	)`

	sqlSearchBodyAppExclTitle = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			1 AS score,true AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind=ANY($24::text[]) AND sd.content LIKE $26 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND td.content LIKE $26 ESCAPE '!'
			)
	)`

	sqlSearchBodyAppExclTitlePinyin = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_kind,sd.object_id,sd.fragment_kind,sd.fragment_id,
			1 AS score,true AS direct
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($23::text[])
			AND sd.fragment_kind=ANY($24::text[]) AND sd.content LIKE $26 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND (td.content LIKE $26 ESCAPE '!' OR td.pinyin LIKE $27 OR td.initials LIKE $27)
			)
	)`

	sqlSearchBodyVisiblePrefix = `, scoped_work_item_hits AS (
		SELECT hit.tenant_id,hit.project_id,hit.object_kind,hit.object_id,hit.fragment_kind,hit.fragment_id,
			hit.score,hit.direct,scope.space_id,scope.admin
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
	),
	visible_body_fragments AS (
		SELECT hit.object_kind,hit.object_id,r.tenant_id,r.id,r.project_id,hit.space_id,hit.admin,
			r.type_id,r.created_at,r.record_header_changed_at,
			hit.fragment_kind,hit.fragment_id,hit.score,hit.direct
		FROM scoped_work_item_hits hit
		JOIN LATERAL (
			SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.status,r.archived_at,r.created_at,
				r.record_header_changed_at,r.flow_config_revision,r.flow_key,r.created_by_member_id,r.attributes
			FROM records r
			WHERE (r.tenant_id,r.project_id,r.id)=(hit.tenant_id,hit.project_id,
				CASE WHEN pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END)
				AND r.deleted_at IS NULL
				AND ($22::text='' OR NOT EXISTS (
					SELECT 1 FROM project_record_number_series series
					WHERE (series.tenant_id,series.project_id,series.id)=(r.tenant_id,r.project_id,r.number_series_id)
						AND series.prefix || '-' || r.record_number::text LIKE $22))
				AND ($5::timestamptz IS NULL OR r.created_at>=$5::timestamptz)
				AND ($6::timestamptz IS NULL OR r.created_at<=$6::timestamptz)
				AND ($9::text[] IS NULL OR r.type_id=ANY($9::text[]))
				AND ($10::text[] IS NULL OR r.created_by_member_id=ANY($10::text[]))
				AND ($12::boolean OR r.archived_at IS NULL)
			LIMIT 1
		) r ON true
		LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
			=(r.tenant_id,r.project_id,r.type_id)
		JOIN LATERAL (
			SELECT COALESCE((
				SELECT status.item->>'category'
				FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE status.item->>'id'=r.status
				LIMIT 1
			),'') AS category
			FROM project_record_flows flow
			WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			LIMIT 1
		) matching_status ON true
		WHERE (hit.admin OR (visible_type.id IS NOT NULL AND `

	sqlSearchBodyDescMid = `)) AND (($25::boolean AND hit.fragment_kind='description' AND EXISTS (
			SELECT 1 FROM field_defs field
			WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,hit.fragment_id)
				AND ` + sqlSearchableField + ` AND `

	sqlSearchBodyMemberCommentMid = `)) OR ($26::boolean AND hit.fragment_kind='comment' AND EXISTS (
			SELECT 1 FROM record_comments comment
			WHERE (comment.tenant_id,comment.project_id,comment.record_id)=(r.tenant_id,r.project_id,r.id)
				AND comment.id=CASE WHEN hit.fragment_kind='comment' AND pg_input_is_valid(hit.fragment_id,'uuid')
					THEN hit.fragment_id::uuid END
				AND comment.deleted_at IS NULL
		)))
			AND ($11::text[] IS NULL OR EXISTS (
				SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
				WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
			))
			AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done')
	),
	visible_records AS (
		SELECT DISTINCT ON (` + sqlSearchPageColumns + `) fragment.*,
			bool_or(fragment_kind='description') OVER object_key AS description_matched,
			bool_or(fragment_kind='comment') OVER object_key AS comment_matched
		FROM visible_body_fragments fragment
		WINDOW object_key AS (PARTITION BY ` + sqlSearchPageColumns + `)
		ORDER BY ` + sqlSearchPageColumns + `,fragment_kind COLLATE "C",fragment_id COLLATE "C"
	),
	tier_timed AS NOT MATERIALIZED (
		SELECT rec.object_kind,rec.object_id,rec.id AS record_id,rec.project_id,rec.space_id,rec.admin,
			rec.fragment_kind,rec.fragment_id,rec.score,rec.direct,
			rec.description_matched,rec.comment_matched,
			GREATEST(rec.created_at,rec.record_header_changed_at,(
				SELECT max(clock.changed_at)
				FROM record_field_clocks clock
				WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
					AND clock.changed_at > GREATEST(rec.created_at,rec.record_header_changed_at)
					AND EXISTS (
						SELECT 1 FROM field_defs field
						WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
							=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	sqlSearchBodyAppMid = `)))
			AND ($11::text[] IS NULL OR EXISTS (
				SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
				WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
			))
			AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done')
	),
	visible_records AS (
		SELECT DISTINCT ON (` + sqlSearchPageColumns + `) fragment.*,
			true AS description_matched,
			false AS comment_matched
		FROM visible_body_fragments fragment
		ORDER BY ` + sqlSearchPageColumns + `,fragment_kind COLLATE "C",fragment_id COLLATE "C"
	),
	tier_timed AS NOT MATERIALIZED (
		SELECT rec.object_kind,rec.object_id,rec.id AS record_id,rec.project_id,rec.space_id,rec.admin,
			rec.fragment_kind,rec.fragment_id,rec.score,rec.direct,
			rec.description_matched,rec.comment_matched,
			GREATEST(rec.created_at,rec.record_header_changed_at,(
				SELECT max(clock.changed_at)
				FROM record_field_clocks clock
				WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
					AND clock.changed_at > GREATEST(rec.created_at,rec.record_header_changed_at)
					AND EXISTS (
						SELECT 1 FROM field_defs field
						WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
							=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	sqlSearchBodyMatSuffix = `
					)
			)) AS visible_updated_at
		FROM visible_records rec
	),
	tier_visible AS MATERIALIZED (
		SELECT * FROM tier_timed
		WHERE ($7::timestamptz IS NULL OR visible_updated_at>=$7::timestamptz)
			AND ($8::timestamptz IS NULL OR visible_updated_at<=$8::timestamptz)
	),
	search_page AS (
		SELECT * FROM tier_visible
		WHERE (NOT $15::boolean OR (score,visible_updated_at,object_kind COLLATE "C",project_id COLLATE "C",object_id COLLATE "C") <
			($16::int,$17::timestamptz,$18::text,$19::text,$20::text))
		ORDER BY ` + sqlSearchPageOrder + ` LIMIT $14::int
	)`

	sqlSearchBodyFooter = `
	SELECT (SELECT count(*)::int FROM (SELECT 1 FROM tier_visible LIMIT $21::int) visible_total),
		COALESCE(jsonb_agg(jsonb_build_object(
			'kind',page.object_kind,'id',page.object_id,'projectId',page.project_id,'spaceId',page.space_id,
			'ownerKind','','ownerId','','title',detail.title,'typeId',detail.type_id,'status',detail.status,
			'statusCategory',detail.status_category,'archived',detail.archived,'createdAt',detail.created_at,
			'updatedAt',page.visible_updated_at,'score',page.score,'direct',page.direct,'displayCode',detail.display_code,'source',source.text,'rich',source.rich,'fileNames',source.file_names,
			'titleMatched',false,'descriptionMatched',page.description_matched,'commentMatched',page.comment_matched
		) ORDER BY page.score DESC,page.visible_updated_at DESC,page.object_kind COLLATE "C" DESC,
			page.project_id COLLATE "C" DESC,page.object_id COLLATE "C" DESC),'[]'::jsonb)
	FROM search_page page
	JOIN LATERAL (
		SELECT r.title,r.type_id,r.status,
			COALESCE((
				SELECT status.item->>'category'
				FROM project_record_flows flow
				CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
					=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
					AND status.item->>'id'=r.status
				LIMIT 1
			),'') AS status_category,
			r.archived_at IS NOT NULL AS archived,r.created_at,` + sqlRecordDisplayCode + ` AS display_code
		FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		LIMIT 1
	) detail ON true
	JOIN LATERAL (
		SELECT CASE WHEN field.kind<>'attachment' THEN r.attributes->>field.id ELSE '' END AS text,field.kind='rich_text' AS rich,
			COALESCE(` + searchtext.FieldFileNames + `,'') AS file_names
		FROM records r JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)
			=(r.tenant_id,r.project_id,r.type_id,page.fragment_id)
		CROSS JOIN LATERAL (SELECT CASE WHEN field.kind='attachment' THEN r.attributes->field.id END AS value) attachment
		WHERE page.fragment_kind='description' AND (r.tenant_id,r.project_id,r.id)=($1,page.project_id,page.record_id)
		UNION ALL
		SELECT comment.body,true,COALESCE(` + searchtext.CommentFileNames + `,'') FROM record_comments comment
		WHERE page.fragment_kind='comment' AND (comment.tenant_id,comment.project_id,comment.record_id)=($1,page.project_id,page.record_id)
			AND comment.id=CASE WHEN pg_input_is_valid(page.fragment_id,'uuid') THEN page.fragment_id::uuid END
	) source ON true`

	// =========================================================================
	// Streaming Count-Only Queries
	// Base params $1..$14: $1..$13 same filters as search, $14=remainingCap
	// Match params start at $15.
	// Note: prefix counts stream unmaterialized (stopping immediately at LIMIT $14);
	// GIN trigram counts materialize matched_search_fragments so PostgreSQL never
	// falls into a LIMIT-biased scan over search_documents_work_item_scope on 0-hit tiers.
	// =========================================================================

	sqlCountTitleLen2 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_id
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title' AND left(sd.content,2)=$16
	)`

	sqlCountTitleLen1 = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_id
		FROM search_documents sd JOIN search_projects p ON (p.tenant_id,p.id)=(sd.tenant_id,sd.project_id)
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.fragment_kind='title' AND left(sd.content,2) LIKE $16 ESCAPE '!'
	)`

	sqlCountTitlePrefix = `, matched_search_fragments AS (
		SELECT sd.tenant_id,sd.project_id,sd.object_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind='title' AND left(sd.content,2)=$17 AND sd.content LIKE $18 ESCAPE '!'
	)`

	sqlCountTitleContains = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind='title' AND sd.content LIKE $18 ESCAPE '!' AND NOT (sd.content LIKE $17 ESCAPE '!')
	)`

	sqlCountTitlePinyin = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind='title' AND (sd.pinyin LIKE $18 OR sd.initials LIKE $18)
			AND NOT (sd.content LIKE $17 ESCAPE '!')
	)`

	sqlCountTitleVisiblePrefix = `, scoped_work_item_hits AS (
		SELECT hit.tenant_id,hit.project_id,hit.object_id,scope.admin
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
	),
	visible_records AS (
		SELECT r.tenant_id,r.project_id,r.id,hit.admin,r.type_id,r.created_at,r.record_header_changed_at
		FROM scoped_work_item_hits hit
		JOIN LATERAL (
			SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.status,r.archived_at,r.created_at,
				r.record_header_changed_at,r.flow_config_revision,r.flow_key,r.created_by_member_id,r.attributes
			FROM records r
			WHERE (r.tenant_id,r.project_id,r.id)=(hit.tenant_id,hit.project_id,
				CASE WHEN pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END)
				AND r.deleted_at IS NULL
				AND ($15::text='' OR NOT EXISTS (
					SELECT 1 FROM project_record_number_series series
					WHERE (series.tenant_id,series.project_id,series.id)=(r.tenant_id,r.project_id,r.number_series_id)
						AND series.prefix || '-' || r.record_number::text LIKE $15))
				AND ($5::timestamptz IS NULL OR r.created_at>=$5::timestamptz)
				AND ($6::timestamptz IS NULL OR r.created_at<=$6::timestamptz)
				AND ($9::text[] IS NULL OR r.type_id=ANY($9::text[]))
				AND ($10::text[] IS NULL OR r.created_by_member_id=ANY($10::text[]))
				AND ($12::boolean OR r.archived_at IS NULL)
			LIMIT 1
		) r ON true
		LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
			=(r.tenant_id,r.project_id,r.type_id)
		JOIN LATERAL (
			SELECT COALESCE((
				SELECT status.item->>'category'
				FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE status.item->>'id'=r.status
				LIMIT 1
			),'') AS category
			FROM project_record_flows flow
			WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			LIMIT 1
		) matching_status ON true
		WHERE (hit.admin OR (visible_type.id IS NOT NULL AND `

	sqlCountTitleUntimedSuffix = `))
			AND ($11::text[] IS NULL OR EXISTS (
				SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
				WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
			))
			AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done')
			AND ($7::timestamptz IS NULL OR true) AND ($8::timestamptz IS NULL OR true)
	)
	SELECT count(*)::int FROM (SELECT 1 FROM visible_records LIMIT $14::int) visible_total`

	sqlCountTitleTimedMid = `))
			AND ($11::text[] IS NULL OR EXISTS (
				SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
				WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
			))
			AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done')
	)
	SELECT count(*)::int FROM (
		SELECT 1 FROM (
			SELECT GREATEST(rec.created_at,rec.record_header_changed_at,(
				SELECT max(clock.changed_at)
				FROM record_field_clocks clock
				WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
					AND clock.changed_at > GREATEST(rec.created_at,rec.record_header_changed_at)
					AND EXISTS (
						SELECT 1 FROM field_defs field
						WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
							=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	sqlCountTimedFooter = `
					)
			)) AS visible_updated_at
			FROM visible_records rec
		) timed
		WHERE ($7::timestamptz IS NULL OR timed.visible_updated_at>=$7::timestamptz)
			AND ($8::timestamptz IS NULL OR timed.visible_updated_at<=$8::timestamptz)
		LIMIT $14::int
	) visible_total`

	sqlCountBodyMemberNoExcl = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id,sd.fragment_kind,sd.fragment_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind=ANY($17::text[]) AND sd.content LIKE $20 ESCAPE '!'
	)`

	sqlCountBodyMemberExclTitle = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id,sd.fragment_kind,sd.fragment_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind=ANY($17::text[]) AND sd.content LIKE $20 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND td.content LIKE $20 ESCAPE '!'
			)
	)`

	sqlCountBodyMemberExclTitlePinyin = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id,sd.fragment_kind,sd.fragment_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind=ANY($17::text[]) AND sd.content LIKE $20 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND (td.content LIKE $20 ESCAPE '!' OR td.pinyin LIKE $21 OR td.initials LIKE $21)
			)
	)`

	sqlCountBodyAppNoExcl = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id,sd.fragment_kind,sd.fragment_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind=ANY($17::text[]) AND sd.content LIKE $19 ESCAPE '!'
	)`

	sqlCountBodyAppExclTitle = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id,sd.fragment_kind,sd.fragment_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind=ANY($17::text[]) AND sd.content LIKE $19 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND td.content LIKE $19 ESCAPE '!'
			)
	)`

	sqlCountBodyAppExclTitlePinyin = `, matched_search_fragments AS MATERIALIZED (
		SELECT sd.tenant_id,sd.project_id,sd.object_id,sd.fragment_kind,sd.fragment_id
		FROM search_documents sd
		WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($16::text[])
			AND sd.fragment_kind=ANY($17::text[]) AND sd.content LIKE $19 ESCAPE '!'
			AND NOT EXISTS (
				SELECT 1 FROM search_documents td
				WHERE (td.tenant_id,td.project_id,td.object_kind,td.object_id,td.fragment_kind,td.fragment_id)
					=($1,sd.project_id,'work_item',sd.object_id,'title','')
					AND (td.content LIKE $19 ESCAPE '!' OR td.pinyin LIKE $20 OR td.initials LIKE $20)
			)
	)`

	sqlCountBodyVisiblePrefix = `, scoped_work_item_hits AS (
		SELECT hit.tenant_id,hit.project_id,hit.object_id,hit.fragment_kind,hit.fragment_id,scope.admin
		FROM matched_search_fragments hit
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
	),
	visible_body_fragments AS (
		SELECT r.tenant_id,r.project_id,r.id,hit.admin,r.type_id,r.created_at,r.record_header_changed_at
		FROM scoped_work_item_hits hit
		JOIN LATERAL (
			SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.status,r.archived_at,r.created_at,
				r.record_header_changed_at,r.flow_config_revision,r.flow_key,r.created_by_member_id,r.attributes
			FROM records r
			WHERE (r.tenant_id,r.project_id,r.id)=(hit.tenant_id,hit.project_id,
				CASE WHEN pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END)
				AND r.deleted_at IS NULL
				AND ($15::text='' OR NOT EXISTS (
					SELECT 1 FROM project_record_number_series series
					WHERE (series.tenant_id,series.project_id,series.id)=(r.tenant_id,r.project_id,r.number_series_id)
						AND series.prefix || '-' || r.record_number::text LIKE $15))
				AND ($5::timestamptz IS NULL OR r.created_at>=$5::timestamptz)
				AND ($6::timestamptz IS NULL OR r.created_at<=$6::timestamptz)
				AND ($9::text[] IS NULL OR r.type_id=ANY($9::text[]))
				AND ($10::text[] IS NULL OR r.created_by_member_id=ANY($10::text[]))
				AND ($12::boolean OR r.archived_at IS NULL)
			LIMIT 1
		) r ON true
		LEFT JOIN entity_types visible_type ON (visible_type.tenant_id,visible_type.project_id,visible_type.id)
			=(r.tenant_id,r.project_id,r.type_id)
		JOIN LATERAL (
			SELECT COALESCE((
				SELECT status.item->>'category'
				FROM jsonb_array_elements(flow.snapshot->'statuses') AS status(item)
				WHERE status.item->>'id'=r.status
				LIMIT 1
			),'') AS category
			FROM project_record_flows flow
			WHERE (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			LIMIT 1
		) matching_status ON true
		WHERE (hit.admin OR (visible_type.id IS NOT NULL AND `

	sqlCountBodyDescMid = `)) AND (($18::boolean AND hit.fragment_kind='description' AND EXISTS (
			SELECT 1 FROM field_defs field
			WHERE (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,hit.fragment_id)
				AND ` + sqlSearchableField + ` AND `

	sqlCountBodyMemberCommentMid = `)) OR ($19::boolean AND hit.fragment_kind='comment' AND EXISTS (
			SELECT 1 FROM record_comments comment
			WHERE (comment.tenant_id,comment.project_id,comment.record_id)=(r.tenant_id,r.project_id,r.id)
				AND comment.id=CASE WHEN hit.fragment_kind='comment' AND pg_input_is_valid(hit.fragment_id,'uuid')
					THEN hit.fragment_id::uuid END
				AND comment.deleted_at IS NULL
		)))
			AND ($11::text[] IS NULL OR EXISTS (
				SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
				WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
			))
			AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done')
	),
	visible_records AS (
		SELECT DISTINCT ON (project_id,id) tenant_id,project_id,id,admin,type_id,created_at,record_header_changed_at
		FROM visible_body_fragments
		ORDER BY project_id,id
	)`

	sqlCountBodyAppMid = `)))
			AND ($11::text[] IS NULL OR EXISTS (
				SELECT 1 FROM unnest($11::text[]) AS participant(member_id)
				WHERE project_record_is_participant(r.tenant_id,r.project_id,r.id,r.created_by_member_id,participant.member_id)
			))
			AND ($13::boolean OR matching_status.category IS DISTINCT FROM 'done')
	),
	visible_records AS (
		SELECT DISTINCT ON (project_id,id) tenant_id,project_id,id,admin,type_id,created_at,record_header_changed_at
		FROM visible_body_fragments
		ORDER BY project_id,id
	)`

	sqlCountBodyUntimedFooter = `
	SELECT count(*)::int FROM (SELECT 1 FROM visible_records WHERE ($7::timestamptz IS NULL OR true) AND ($8::timestamptz IS NULL OR true) LIMIT $14::int) visible_total`

	sqlCountBodyTimedMid = `
	SELECT count(*)::int FROM (
		SELECT 1 FROM (
			SELECT GREATEST(rec.created_at,rec.record_header_changed_at,(
				SELECT max(clock.changed_at)
				FROM record_field_clocks clock
				WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(rec.tenant_id,rec.project_id,rec.id)
					AND clock.changed_at > GREATEST(rec.created_at,rec.record_header_changed_at)
					AND EXISTS (
						SELECT 1 FROM field_defs field
						WHERE (field.tenant_id,field.project_id,field.type_id,field.id)
							=(clock.tenant_id,clock.project_id,rec.type_id,clock.field_id) AND `

	// Single-scan GIN probe for post-prefix tiers (T2 contains, T3 pinyin, T4 body).
	// Runs only when Tier 1 (title prefix) did not already saturate both page and count.
	// Returning false for a tier proves zero candidate documents exist in authorized projects,
	// letting sparse queries skip empty GIN scans and extra planner round-trips.
	sqlProbeRemainingContains = `/* search remaining tiers */ SELECT
		COALESCE(bool_or(sd.fragment_kind='title' AND NOT (sd.content LIKE $4 ESCAPE '!')),false),
		false,
		COALESCE(bool_or(sd.fragment_kind=ANY($3::text[])),false)
	FROM search_documents sd
	WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($2::text[])
		AND sd.fragment_kind=ANY($5::text[]) AND sd.content LIKE $6 ESCAPE '!'`

	sqlProbeRemainingContainsPinyin = `/* search remaining tiers */ SELECT
		COALESCE(bool_or(sd.fragment_kind='title' AND sd.content LIKE $6 ESCAPE '!' AND NOT (sd.content LIKE $4 ESCAPE '!')),false),
		COALESCE(bool_or(sd.fragment_kind='title' AND (sd.pinyin LIKE $7 OR sd.initials LIKE $7) AND NOT (sd.content LIKE $6 ESCAPE '!')),false),
		COALESCE(bool_or(sd.fragment_kind=ANY($3::text[]) AND sd.content LIKE $6 ESCAPE '!'),false)
	FROM search_documents sd
	WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($2::text[])
		AND sd.fragment_kind=ANY($5::text[])
		AND ((sd.content LIKE $6 ESCAPE '!') OR (sd.fragment_kind='title' AND (sd.pinyin LIKE $7 OR sd.initials LIKE $7)))`

	sqlProbeRemainingTitlePinyin = `/* search remaining tiers */ SELECT
		COALESCE(bool_or(sd.content LIKE $4 ESCAPE '!' AND NOT (sd.content LIKE $3 ESCAPE '!')),false),
		COALESCE(bool_or((sd.pinyin LIKE $5 OR sd.initials LIKE $5) AND NOT (sd.content LIKE $4 ESCAPE '!')),false),
		false
	FROM search_documents sd
	WHERE sd.tenant_id=$1 AND sd.object_kind='work_item' AND sd.project_id=ANY($2::text[])
		AND sd.fragment_kind='title'
		AND ((sd.content LIKE $4 ESCAPE '!') OR (sd.pinyin LIKE $5 OR sd.initials LIKE $5))`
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

type workItemTitleTier uint8

const (
	tierTitleLen1 workItemTitleTier = iota
	tierTitleLen2
	tierTitlePrefix
	tierTitleContains
	tierTitlePinyin
	tierRecordCode
)

func searchPrefixTwoRunes(exact string) string {
	runes := []rune(exact)
	if len(runes) <= 2 {
		return exact
	}
	return string(runes[:2])
}

func decodeSearchPageRows(raw []byte) ([]searchPageRow, error) {
	var rows []searchPageRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func execWorkItemSearch(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	input searchquery.GlobalSearchInput, position searchPosition, mode searchMatchMode, pinyin string,
	scopedProjectIDs []string, titleOnly, suggest bool,
) (int, []searchPageRow, error) {
	exact := input.Query
	var code *recordCode
	if slices.Contains(input.MatchScopes, "title") {
		code = parseRecordCode(exact)
	}
	prefix2 := searchPrefixTwoRunes(exact)
	escaped := searchLikeEscaper.Replace(exact)
	prefix := escaped + "%"
	contains := "%" + escaped + "%"
	pinyinPattern := "%" + pinyin + "%"

	if suggest {
		rows, err := execWorkItemSuggest(ctx, tx, subject, application, mode, scopedProjectIDs, exact, prefix2, prefix, contains, pinyinPattern, code, input.Limit)
		return 0, rows, err
	}

	pageTarget := input.Limit + 1
	countCap := searchTotalCap + 1
	includeTitle := slices.Contains(input.MatchScopes, "title")
	allowDesc := !titleOnly && slices.Contains(input.MatchScopes, "description")
	allowComment := !titleOnly && !application && slices.Contains(input.MatchScopes, "comment")
	hasBody := allowDesc || allowComment
	bodyScopes := make([]string, 0, 2)
	if allowDesc {
		bodyScopes = append(bodyScopes, "description")
	}
	if allowComment {
		bodyScopes = append(bodyScopes, "comment")
	}

	includeArchived := input.IncludeArchived && !application
	actorID := subject.MemberID()
	if application {
		actorID = subject.InstallationID()
	}
	timed := input.UpdatedFrom != nil || input.UpdatedTo != nil

	filterBase := []any{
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
	}

	// The code tier passes no pattern, because it returns what the others leave out.
	makePageBase := func(remaining int, applyCursor bool, remCap int, codePattern string) []any {
		args := make([]any, 0, 30)
		args = append(args, filterBase...)
		args = append(args,
			remaining,
			applyCursor,
			position.Score,
			position.UpdatedAt,
			position.Kind,
			position.ProjectID,
			position.ID,
			remCap,
			codePattern,
		)
		return args
	}

	var collected []searchPageRow
	total := 0
	hasCursor := position.Score != 0

	var titleTiers []workItemTitleTier
	if includeTitle {
		switch mode {
		case matchLen1:
			titleTiers = []workItemTitleTier{tierTitleLen1}
		case matchLen2:
			titleTiers = []workItemTitleTier{tierTitleLen2}
		case matchContainsPinyin:
			titleTiers = []workItemTitleTier{tierTitlePrefix, tierTitleContains, tierTitlePinyin}
		default:
			titleTiers = []workItemTitleTier{tierTitlePrefix, tierTitleContains}
		}
	}

	if code != nil {
		titleTiers = append([]workItemTitleTier{tierRecordCode}, titleTiers...)
	}

	tierMaxScore := func(tier workItemTitleTier) int {
		switch tier {
		case tierRecordCode:
			return scoreFullRecordCode
		case tierTitleLen1, tierTitleLen2, tierTitlePrefix:
			return 5
		case tierTitleContains:
			return 3
		default:
			return 2
		}
	}
	tierMinScore := func(tier workItemTitleTier) int {
		switch tier {
		case tierRecordCode:
			return scoreRecordCode
		case tierTitleLen1, tierTitleLen2, tierTitlePrefix:
			return 4
		case tierTitleContains:
			return 3
		default:
			return 2
		}
	}

	hasTitleContains, hasTitlePinyin, hasBodyDocs := true, mode == matchContainsPinyin, hasBody
	probedRemaining := false
	probeRemaining := func() error {
		if probedRemaining {
			return nil
		}
		probedRemaining = true
		if !includeTitle || (mode != matchContains && mode != matchContainsPinyin) {
			return nil
		}
		var err error
		hasTitleContains, hasTitlePinyin, hasBodyDocs, err = probeWorkItemRemainingTiers(
			ctx, tx, subject.TenantID(), scopedProjectIDs, bodyScopes,
			hasBody, mode == matchContainsPinyin, prefix, contains, pinyinPattern,
		)
		return err
	}

	for _, tier := range titleTiers {
		if tier == tierTitleContains || tier == tierTitlePinyin {
			if len(collected) >= pageTarget && total >= countCap {
				break
			}
			if err := probeRemaining(); err != nil {
				return 0, nil, err
			}
			if tier == tierTitleContains && !hasTitleContains {
				continue
			}
			if tier == tierTitlePinyin && !hasTitlePinyin {
				continue
			}
		}
		needRows := len(collected) < pageTarget && (!hasCursor || position.Score >= tierMinScore(tier))
		needCount := total < countCap
		if !needRows && !needCount {
			break
		}
		remCap := countCap - total
		if remCap < 0 {
			remCap = 0
		}
		if tier == tierRecordCode {
			requested := 0
			if needRows {
				requested = pageTarget
			}
			tierCount, raw, err := execRecordCodePage(ctx, tx, application, makePageBase(requested, needRows && hasCursor, remCap, ""),
				scopedProjectIDs, allowDesc, allowComment, contains, code)
			if err != nil {
				return 0, nil, err
			}
			rows, err := decodeSearchPageRows(raw)
			if err != nil {
				return 0, nil, err
			}
			collected, total = append(collected, rows...), min(tierCount, countCap)
		} else if needRows {
			requested := pageTarget - len(collected)
			applyCursor := hasCursor && position.Score <= tierMaxScore(tier)
			stream := !timed && !applyCursor
			pageBase := makePageBase(requested, applyCursor, max(remCap, 1), code.pattern())
			tierCount, raw, err := execWorkItemTitleTierPage(
				ctx, tx, application, titleOnly, stream, tier, pageBase,
				scopedProjectIDs, allowDesc, allowComment, exact, prefix2, prefix, contains, pinyinPattern,
			)
			if err != nil {
				return 0, nil, err
			}
			rows, err := decodeSearchPageRows(raw)
			if err != nil {
				return 0, nil, err
			}
			collected = append(collected, rows...)
			if needCount {
				if tierCount < 0 {
					// Streamed without cursor/time filter: fewer rows than requested means
					// this tier is exhausted and len(rows) is its exact count.
					if len(rows) < requested {
						tierCount = len(rows)
					} else {
						countBase := append(slices.Clone(filterBase), remCap, code.pattern())
						tierCount, err = execWorkItemTitleTierCount(
							ctx, tx, application, false, tier, countBase,
							scopedProjectIDs, exact, prefix2, prefix, contains, pinyinPattern,
						)
						if err != nil {
							return 0, nil, err
						}
					}
				}
				total += tierCount
				if total > countCap {
					total = countCap
				}
			}
		} else if needCount {
			countBase := append(slices.Clone(filterBase), remCap, code.pattern())
			tierCount, err := execWorkItemTitleTierCount(
				ctx, tx, application, timed, tier, countBase,
				scopedProjectIDs, exact, prefix2, prefix, contains, pinyinPattern,
			)
			if err != nil {
				return 0, nil, err
			}
			total += tierCount
			if total > countCap {
				total = countCap
			}
		}
	}

	if hasBody {
		needRows := len(collected) < pageTarget
		needCount := total < countCap
		if (needRows || needCount) && includeTitle {
			if err := probeRemaining(); err != nil {
				return 0, nil, err
			}
		}
		if !hasBodyDocs {
			return total, collected, nil
		}
		// Record-level visibility and filters are identical between title and body
		// fragments, so if all title tiers already ran and produced zero visible
		// matches (total == 0), no visible body row can match in title either and
		// we can skip the per-row NOT EXISTS title anti-join completely.
		excludeTitle := includeTitle && total > 0
		remCap := countCap - total
		if remCap < 0 {
			remCap = 0
		}
		if needRows {
			applyCursor := hasCursor && position.Score == 1
			pageBase := makePageBase(pageTarget-len(collected), applyCursor, max(remCap, 1), code.pattern())
			tierCount, raw, err := execWorkItemBodyTierPage(
				ctx, tx, application, excludeTitle, mode == matchContainsPinyin, pageBase,
				scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains, pinyinPattern,
			)
			if err != nil {
				return 0, nil, err
			}
			rows, err := decodeSearchPageRows(raw)
			if err != nil {
				return 0, nil, err
			}
			collected = append(collected, rows...)
			if needCount {
				total += tierCount
				if total > countCap {
					total = countCap
				}
			}
		} else if needCount {
			countBase := append(slices.Clone(filterBase), remCap, code.pattern())
			tierCount, err := execWorkItemBodyTierCount(
				ctx, tx, application, timed, excludeTitle, mode == matchContainsPinyin, countBase,
				scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains, pinyinPattern,
			)
			if err != nil {
				return 0, nil, err
			}
			total += tierCount
			if total > countCap {
				total = countCap
			}
		}
	}

	return total, collected, nil
}

func execWorkItemSuggest(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	mode searchMatchMode, scopedProjectIDs []string, exact, prefix2, prefix, contains, pinyinPattern string, code *recordCode, limit int,
) ([]searchPageRow, error) {
	var tiers []workItemTitleTier
	switch mode {
	case matchLen1:
		tiers = []workItemTitleTier{tierTitleLen1}
	case matchLen2:
		tiers = []workItemTitleTier{tierTitleLen2}
	case matchContainsPinyin:
		tiers = []workItemTitleTier{tierTitlePrefix, tierTitleContains, tierTitlePinyin}
	default:
		tiers = []workItemTitleTier{tierTitlePrefix, tierTitleContains}
	}

	if code != nil {
		tiers = append([]workItemTitleTier{tierRecordCode}, tiers...)
	}

	var collected []searchPageRow
	hasTitleContains, hasTitlePinyin := true, mode == matchContainsPinyin
	probed := false
	for _, tier := range tiers {
		if len(collected) >= limit {
			break
		}
		if (tier == tierTitleContains || tier == tierTitlePinyin) && mode == matchContainsPinyin && !probed {
			probed = true
			var err error
			hasTitleContains, hasTitlePinyin, _, err = probeWorkItemRemainingTiers(
				ctx, tx, subject.TenantID(), scopedProjectIDs, nil,
				false, true, prefix, contains, pinyinPattern,
			)
			if err != nil {
				return nil, err
			}
		}
		if tier == tierTitleContains && !hasTitleContains {
			continue
		}
		if tier == tierTitlePinyin && !hasTitlePinyin {
			continue
		}
		raw, err := execWorkItemSuggestTier(
			ctx, tx, subject, application, tier, limit-len(collected),
			scopedProjectIDs, exact, prefix2, prefix, contains, pinyinPattern, code,
		)
		if err != nil {
			return nil, err
		}
		rows, err := decodeSearchPageRows(raw)
		if err != nil {
			return nil, err
		}
		collected = append(collected, rows...)
	}
	return collected, nil
}

func probeWorkItemRemainingTiers(
	ctx context.Context, tx *sql.Tx, tenantID string, scopedProjectIDs, bodyScopes []string,
	hasBody, pinyin bool, prefix, contains, pinyinPattern string,
) (bool, bool, bool, error) {
	var hasContains, hasPinyin, hasBodyDocs bool
	var err error
	if !hasBody {
		if !pinyin {
			return true, false, false, nil
		}
		err = tx.QueryRowContext(ctx, sqlProbeRemainingTitlePinyin,
			tenantID, scopedProjectIDs, prefix, contains, pinyinPattern,
		).Scan(&hasContains, &hasPinyin, &hasBodyDocs)
		return hasContains, hasPinyin, hasBodyDocs, err
	}
	allScopes := append([]string{"title"}, bodyScopes...)
	if pinyin {
		err = tx.QueryRowContext(ctx, sqlProbeRemainingContainsPinyin,
			tenantID, scopedProjectIDs, bodyScopes, prefix, allScopes, contains, pinyinPattern,
		).Scan(&hasContains, &hasPinyin, &hasBodyDocs)
		return hasContains, hasPinyin, hasBodyDocs, err
	}
	err = tx.QueryRowContext(ctx, sqlProbeRemainingContains,
		tenantID, scopedProjectIDs, bodyScopes, prefix, allScopes, contains,
	).Scan(&hasContains, &hasPinyin, &hasBodyDocs)
	return hasContains, hasPinyin, hasBodyDocs, err
}

func execWorkItemSuggestTier(
	ctx context.Context, tx *sql.Tx, subject authz.Subject, application bool,
	tier workItemTitleTier, limit int,
	scopedProjectIDs []string, exact, prefix2, prefix, contains, pinyinPattern string, code *recordCode,
) ([]byte, error) {
	if tier == tierRecordCode {
		actorID := subject.MemberID()
		if application {
			actorID = subject.InstallationID()
		}
		return execRecordCodeSuggest(ctx, tx, application, subject.TenantID(), actorID, limit, scopedProjectIDs, code)
	}
	codePattern := code.pattern()
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
		tail := sqlSuggestBatchPrefix + typeVis + sqlSuggestBatchMid + fieldTime + sqlSuggestFooter
		switch tier {
		case tierTitleLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlSuggestTierLen2+tail,
				subject.TenantID(), subject.InstallationID(), limit, codePattern, exact).Scan(&raw)
		case tierTitleLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlSuggestTierLen1+tail,
				subject.TenantID(), subject.InstallationID(), limit, codePattern, exact, prefix).Scan(&raw)
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlSuggestTierPrefix+tail,
				subject.TenantID(), subject.InstallationID(), limit, codePattern, scopedProjectIDs, prefix2, exact, prefix).Scan(&raw)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlSuggestTierContains+tail,
				subject.TenantID(), subject.InstallationID(), limit, codePattern, scopedProjectIDs, prefix, contains).Scan(&raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlSuggestTierPinyin+tail,
				subject.TenantID(), subject.InstallationID(), limit, codePattern, scopedProjectIDs, contains, pinyinPattern).Scan(&raw)
		}
		return raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
	tail := sqlSuggestBatchPrefix + typeVis + sqlSuggestBatchMid + fieldTime + sqlSuggestFooter
	switch tier {
	case tierTitleLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlSuggestTierLen2+tail,
			subject.TenantID(), subject.MemberID(), limit, codePattern, exact).Scan(&raw)
	case tierTitleLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlSuggestTierLen1+tail,
			subject.TenantID(), subject.MemberID(), limit, codePattern, exact, prefix).Scan(&raw)
	case tierTitlePrefix:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlSuggestTierPrefix+tail,
			subject.TenantID(), subject.MemberID(), limit, codePattern, scopedProjectIDs, prefix2, exact, prefix).Scan(&raw)
	case tierTitleContains:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlSuggestTierContains+tail,
			subject.TenantID(), subject.MemberID(), limit, codePattern, scopedProjectIDs, prefix, contains).Scan(&raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlSuggestTierPinyin+tail,
			subject.TenantID(), subject.MemberID(), limit, codePattern, scopedProjectIDs, contains, pinyinPattern).Scan(&raw)
	}
	return raw, err
}

func execWorkItemTitleTierPage(
	ctx context.Context, tx *sql.Tx, application, titleOnly, stream bool, tier workItemTitleTier, base []any,
	scopedProjectIDs []string, allowDesc, allowComment bool, exact, prefix2, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	if stream {
		return execWorkItemTitleTierPageStream(ctx, tx, application, titleOnly, tier, base,
			scopedProjectIDs, allowDesc, allowComment, exact, prefix2, prefix, contains, pinyinPattern)
	}
	return execWorkItemTitleTierPageMat(ctx, tx, application, titleOnly, tier, base,
		scopedProjectIDs, allowDesc, allowComment, exact, prefix2, prefix, contains, pinyinPattern)
}

func execWorkItemTitleTierPageStream(
	ctx context.Context, tx *sql.Tx, application, titleOnly bool, tier workItemTitleTier, base []any,
	scopedProjectIDs []string, allowDesc, allowComment bool, exact, prefix2, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
		mid := sqlSearchTitleBatchPrefix + typeVis + sqlSearchTitleStreamMid + fieldTime + sqlSearchTitleStreamSuffix
		if titleOnly {
			tail := mid + sqlSearchTitleOnlyStreamFooter
			switch tier {
			case tierTitleLen2:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleLen2+tail,
					append(base, exact)...).Scan(&total, &raw)
			case tierTitleLen1:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleLen1+tail,
					append(base, exact, prefix)...).Scan(&total, &raw)
			case tierTitlePrefix:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleOnlyPrefix+tail,
					append(base, scopedProjectIDs, prefix2, exact, prefix)...).Scan(&total, &raw)
			case tierTitleContains:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleOnlyContains+tail,
					append(base, scopedProjectIDs, prefix, contains)...).Scan(&total, &raw)
			default:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleOnlyPinyin+tail,
					append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total, &raw)
			}
			return total, raw, err
		}
		descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("page.admin"))
		tail := mid + sqlSearchTitleMultiStreamPrefix + sqlSearchTitleMultiAppDescMid + descRead + sqlSearchTitleMultiAppSuffix
		switch tier {
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleMultiAppPrefix+tail,
				append(base, scopedProjectIDs, allowDesc, contains, prefix2, exact, prefix)...).Scan(&total, &raw)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleMultiAppContains+tail,
				append(base, scopedProjectIDs, allowDesc, contains, prefix)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleMultiAppPinyin+tail,
				append(base, scopedProjectIDs, allowDesc, contains, pinyinPattern)...).Scan(&total, &raw)
		}
		return total, raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
	mid := sqlSearchTitleBatchPrefix + typeVis + sqlSearchTitleStreamMid + fieldTime + sqlSearchTitleStreamSuffix
	if titleOnly {
		tail := mid + sqlSearchTitleOnlyStreamFooter
		switch tier {
		case tierTitleLen2:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleLen2+tail,
				append(base, exact)...).Scan(&total, &raw)
		case tierTitleLen1:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleLen1+tail,
				append(base, exact, prefix)...).Scan(&total, &raw)
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleOnlyPrefix+tail,
				append(base, scopedProjectIDs, prefix2, exact, prefix)...).Scan(&total, &raw)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleOnlyContains+tail,
				append(base, scopedProjectIDs, prefix, contains)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleOnlyPinyin+tail,
				append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total, &raw)
		}
		return total, raw, err
	}
	descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("page.admin"))
	tail := mid + sqlSearchTitleMultiStreamPrefix + sqlSearchTitleMultiMemberDescMid + descRead + sqlSearchTitleMultiMemberCommentSuffix
	switch tier {
	case tierTitlePrefix:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleMultiMemberPrefix+tail,
			append(base, scopedProjectIDs, allowDesc, allowComment, contains, prefix2, exact, prefix)...).Scan(&total, &raw)
	case tierTitleContains:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleMultiMemberContains+tail,
			append(base, scopedProjectIDs, allowDesc, allowComment, contains, prefix)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleMultiMemberPinyin+tail,
			append(base, scopedProjectIDs, allowDesc, allowComment, contains, pinyinPattern)...).Scan(&total, &raw)
	}
	return total, raw, err
}

func execWorkItemTitleTierPageMat(
	ctx context.Context, tx *sql.Tx, application, titleOnly bool, tier workItemTitleTier, base []any,
	scopedProjectIDs []string, allowDesc, allowComment bool, exact, prefix2, prefix, contains, pinyinPattern string,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
		mid := sqlSearchTitleBatchPrefix + typeVis + sqlSearchTitleMatMid + fieldTime + sqlSearchTitleMatSuffix
		if titleOnly {
			tail := mid + sqlSearchTitleOnlyMatFooter
			switch tier {
			case tierTitleLen2:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleLen2+tail,
					append(base, exact)...).Scan(&total, &raw)
			case tierTitleLen1:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleLen1+tail,
					append(base, exact, prefix)...).Scan(&total, &raw)
			case tierTitlePrefix:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleOnlyPrefix+tail,
					append(base, scopedProjectIDs, prefix2, exact, prefix)...).Scan(&total, &raw)
			case tierTitleContains:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleOnlyContains+tail,
					append(base, scopedProjectIDs, prefix, contains)...).Scan(&total, &raw)
			default:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleOnlyPinyin+tail,
					append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total, &raw)
			}
			return total, raw, err
		}
		descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("page.admin"))
		tail := mid + sqlSearchTitleMultiMatPrefix + sqlSearchTitleMultiAppDescMid + descRead + sqlSearchTitleMultiAppSuffix
		switch tier {
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleMultiAppPrefix+tail,
				append(base, scopedProjectIDs, allowDesc, contains, prefix2, exact, prefix)...).Scan(&total, &raw)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleMultiAppContains+tail,
				append(base, scopedProjectIDs, allowDesc, contains, prefix)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchTitleMultiAppPinyin+tail,
				append(base, scopedProjectIDs, allowDesc, contains, pinyinPattern)...).Scan(&total, &raw)
		}
		return total, raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
	mid := sqlSearchTitleBatchPrefix + typeVis + sqlSearchTitleMatMid + fieldTime + sqlSearchTitleMatSuffix
	if titleOnly {
		tail := mid + sqlSearchTitleOnlyMatFooter
		switch tier {
		case tierTitleLen2:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleLen2+tail,
				append(base, exact)...).Scan(&total, &raw)
		case tierTitleLen1:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleLen1+tail,
				append(base, exact, prefix)...).Scan(&total, &raw)
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleOnlyPrefix+tail,
				append(base, scopedProjectIDs, prefix2, exact, prefix)...).Scan(&total, &raw)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleOnlyContains+tail,
				append(base, scopedProjectIDs, prefix, contains)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleOnlyPinyin+tail,
				append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total, &raw)
		}
		return total, raw, err
	}
	descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("page.admin"))
	tail := mid + sqlSearchTitleMultiMatPrefix + sqlSearchTitleMultiMemberDescMid + descRead + sqlSearchTitleMultiMemberCommentSuffix
	switch tier {
	case tierTitlePrefix:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleMultiMemberPrefix+tail,
			append(base, scopedProjectIDs, allowDesc, allowComment, contains, prefix2, exact, prefix)...).Scan(&total, &raw)
	case tierTitleContains:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleMultiMemberContains+tail,
			append(base, scopedProjectIDs, allowDesc, allowComment, contains, prefix)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchTitleMultiMemberPinyin+tail,
			append(base, scopedProjectIDs, allowDesc, allowComment, contains, pinyinPattern)...).Scan(&total, &raw)
	}
	return total, raw, err
}

func execWorkItemTitleTierCount(
	ctx context.Context, tx *sql.Tx, application, timed bool, tier workItemTitleTier, base []any,
	scopedProjectIDs []string, exact, prefix2, prefix, contains, pinyinPattern string,
) (int, error) {
	var total int
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		if timed {
			fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
			tail := sqlCountTitleVisiblePrefix + typeVis + sqlCountTitleTimedMid + fieldTime + sqlCountTimedFooter
			switch tier {
			case tierTitleLen2:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitleLen2+tail, append(base, exact)...).Scan(&total)
			case tierTitleLen1:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitleLen1+tail, append(base, prefix)...).Scan(&total)
			case tierTitlePrefix:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitlePrefix+tail, append(base, scopedProjectIDs, prefix2, prefix)...).Scan(&total)
			case tierTitleContains:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitleContains+tail, append(base, scopedProjectIDs, prefix, contains)...).Scan(&total)
			default:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitlePinyin+tail, append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total)
			}
			return total, err
		}
		tail := sqlCountTitleVisiblePrefix + typeVis + sqlCountTitleUntimedSuffix
		switch tier {
		case tierTitleLen2:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitleLen2+tail, append(base, exact)...).Scan(&total)
		case tierTitleLen1:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitleLen1+tail, append(base, prefix)...).Scan(&total)
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitlePrefix+tail, append(base, scopedProjectIDs, prefix2, prefix)...).Scan(&total)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitleContains+tail, append(base, scopedProjectIDs, prefix, contains)...).Scan(&total)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountTitlePinyin+tail, append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total)
		}
		return total, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	if timed {
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
		tail := sqlCountTitleVisiblePrefix + typeVis + sqlCountTitleTimedMid + fieldTime + sqlCountTimedFooter
		switch tier {
		case tierTitleLen2:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitleLen2+tail, append(base, exact)...).Scan(&total)
		case tierTitleLen1:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitleLen1+tail, append(base, prefix)...).Scan(&total)
		case tierTitlePrefix:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitlePrefix+tail, append(base, scopedProjectIDs, prefix2, prefix)...).Scan(&total)
		case tierTitleContains:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitleContains+tail, append(base, scopedProjectIDs, prefix, contains)...).Scan(&total)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitlePinyin+tail, append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total)
		}
		return total, err
	}
	tail := sqlCountTitleVisiblePrefix + typeVis + sqlCountTitleUntimedSuffix
	switch tier {
	case tierTitleLen2:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitleLen2+tail, append(base, exact)...).Scan(&total)
	case tierTitleLen1:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitleLen1+tail, append(base, prefix)...).Scan(&total)
	case tierTitlePrefix:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitlePrefix+tail, append(base, scopedProjectIDs, prefix2, prefix)...).Scan(&total)
	case tierTitleContains:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitleContains+tail, append(base, scopedProjectIDs, prefix, contains)...).Scan(&total)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountTitlePinyin+tail, append(base, scopedProjectIDs, contains, pinyinPattern)...).Scan(&total)
	}
	return total, err
}

func execWorkItemBodyTierPage(
	ctx context.Context, tx *sql.Tx, application, excludeTitle, pinyin bool, base []any,
	scopedProjectIDs, bodyScopes []string, allowDesc, allowComment bool, contains, pinyinPattern string,
) (int, []byte, error) {
	var total int
	var raw []byte
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("hit.admin"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
		tail := sqlSearchBodyVisiblePrefix + typeVis + sqlSearchBodyDescMid + descRead + sqlSearchBodyAppMid +
			fieldTime + sqlSearchBodyMatSuffix + sqlSearchBodyFooter
		switch {
		case !excludeTitle:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchBodyAppNoExcl+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, contains)...).Scan(&total, &raw)
		case pinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchBodyAppExclTitlePinyin+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, contains, pinyinPattern)...).Scan(&total, &raw)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchBodyAppExclTitle+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, contains)...).Scan(&total, &raw)
		}
		return total, raw, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("hit.admin"))
	fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
	tail := sqlSearchBodyVisiblePrefix + typeVis + sqlSearchBodyDescMid + descRead + sqlSearchBodyMemberCommentMid +
		fieldTime + sqlSearchBodyMatSuffix + sqlSearchBodyFooter
	switch {
	case !excludeTitle:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchBodyMemberNoExcl+tail,
			append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains)...).Scan(&total, &raw)
	case pinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchBodyMemberExclTitlePinyin+tail,
			append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains, pinyinPattern)...).Scan(&total, &raw)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchBodyMemberExclTitle+tail,
			append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains)...).Scan(&total, &raw)
	}
	return total, raw, err
}

func execWorkItemBodyTierCount(
	ctx context.Context, tx *sql.Tx, application, timed, excludeTitle, pinyin bool, base []any,
	scopedProjectIDs, bodyScopes []string, allowDesc, allowComment bool, contains, pinyinPattern string,
) (int, error) {
	var total int
	var err error
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("hit.admin"))
		if timed {
			fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
			tail := sqlCountBodyVisiblePrefix + typeVis + sqlCountBodyDescMid + descRead + sqlCountBodyAppMid +
				sqlCountBodyTimedMid + fieldTime + sqlCountTimedFooter
			switch {
			case !excludeTitle:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountBodyAppNoExcl+tail,
					append(base, scopedProjectIDs, bodyScopes, allowDesc, contains)...).Scan(&total)
			case pinyin:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountBodyAppExclTitlePinyin+tail,
					append(base, scopedProjectIDs, bodyScopes, allowDesc, contains, pinyinPattern)...).Scan(&total)
			default:
				err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountBodyAppExclTitle+tail,
					append(base, scopedProjectIDs, bodyScopes, allowDesc, contains)...).Scan(&total)
			}
			return total, err
		}
		tail := sqlCountBodyVisiblePrefix + typeVis + sqlCountBodyDescMid + descRead + sqlCountBodyAppMid + sqlCountBodyUntimedFooter
		switch {
		case !excludeTitle:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountBodyAppNoExcl+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, contains)...).Scan(&total)
		case pinyin:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountBodyAppExclTitlePinyin+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, contains, pinyinPattern)...).Scan(&total)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlCountBodyAppExclTitle+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, contains)...).Scan(&total)
		}
		return total, err
	}

	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("hit.admin"))
	if timed {
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
		tail := sqlCountBodyVisiblePrefix + typeVis + sqlCountBodyDescMid + descRead + sqlCountBodyMemberCommentMid +
			sqlCountBodyTimedMid + fieldTime + sqlCountTimedFooter
		switch {
		case !excludeTitle:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountBodyMemberNoExcl+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains)...).Scan(&total)
		case pinyin:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountBodyMemberExclTitlePinyin+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains, pinyinPattern)...).Scan(&total)
		default:
			err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountBodyMemberExclTitle+tail,
				append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains)...).Scan(&total)
		}
		return total, err
	}
	tail := sqlCountBodyVisiblePrefix + typeVis + sqlCountBodyDescMid + descRead + sqlCountBodyMemberCommentMid + sqlCountBodyUntimedFooter
	switch {
	case !excludeTitle:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountBodyMemberNoExcl+tail,
			append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains)...).Scan(&total)
	case pinyin:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountBodyMemberExclTitlePinyin+tail,
			append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains, pinyinPattern)...).Scan(&total)
	default:
		err = tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlCountBodyMemberExclTitle+tail,
			append(base, scopedProjectIDs, bodyScopes, allowDesc, allowComment, contains)...).Scan(&total)
	}
	return total, err
}
