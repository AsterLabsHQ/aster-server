package search

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	sqlRecentCandidates = `, matched_search_fragments(tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id,score,direct) AS (
		SELECT tenant_id,project_id,object_kind,object_id,'title','',5,true
		FROM search_recent_items WHERE (tenant_id,member_id)=($1,$2)
	), recent_search_visible(object_kind,object_id,project_id,space_id,owner_kind,owner_id,title,type_id,status,status_category,
		archived,created_at,updated_at,fragment_kind,fragment_id,score,direct,document_project_id) AS (`

	sqlRecentWorkItemsHead = `WITH scoped_work_item_hits AS MATERIALIZED (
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

	sqlRecentSelectPrefix = `)
	SELECT item.object_kind,item.object_id,item.project_id,item.space_id,item.owner_kind,item.owner_id,
		item.title,item.type_id,item.status,item.status_category,item.archived,item.created_at,
		GREATEST(item.updated_at, visible_field_time.changed_at),recent.accessed_at,COALESCE((
			SELECT ` + sqlRecordDisplayCode + ` FROM records r
			WHERE (r.tenant_id,r.project_id,r.id)=($1,item.project_id,CASE WHEN item.object_kind='work_item' THEN item.object_id::uuid END)
		),'')
	FROM recent_search_visible item LEFT JOIN LATERAL (
		SELECT max(clock.changed_at) AS changed_at
		FROM (SELECT $1::text AS tenant_id, item.project_id,
			CASE WHEN item.object_kind='work_item' THEN item.object_id::uuid END AS id) coordinate
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(coordinate.tenant_id,coordinate.project_id)
		JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id)=
			(coordinate.tenant_id,coordinate.project_id,coordinate.id)
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)=
			(clock.tenant_id,clock.project_id,item.type_id,clock.field_id)
		WHERE clock.changed_at > item.updated_at AND `

	sqlRecentSelectSuffix = `) visible_field_time ON true
	JOIN search_recent_items recent
		ON (recent.tenant_id,recent.member_id,recent.object_kind,recent.object_id)=($1,$2,item.object_kind,item.object_id)
		AND recent.project_id IS NOT DISTINCT FROM NULLIF(item.project_id,'')
	ORDER BY recent.accessed_at DESC,item.object_kind COLLATE "C",item.project_id COLLATE "C",item.object_id COLLATE "C"
	LIMIT $3`
)

// The caller has checked the member's identity in this transaction.
func readRecentSearchItems(ctx context.Context, scope authz.Context[sql.Tx]) ([]searchquery.RecentSearchItem, error) {
	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	viewGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("group_grant.tenant_id"), authzsql.Ref("group_grant.project_id"),
		authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("group_grant.group_id")),
	)
	typeGroupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
		authzsql.Param(2), authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	fieldTime := authzsql.FieldReadable(authzsql.Table("coordinate"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("scope.admin"))

	statement := sqlScopesMemberUnfiltered + sqlRecentCandidates +
		sqlRecentWorkItemsHead + typeVis + `)) AND (hit.fragment_kind='title')` +
		` UNION ALL ` +
		sqlVisibleProjectViewsHead + sqlProjectViewGrantJoinPrefix + viewGroupGrant + sqlProjectViewGrantJoinSuffix +
		` WHERE hit.object_kind='view' AND ` + sqlSavedViewAccessibleAndTypePrefix + typeGroupGrant + sqlSavedViewAccessibleAndTypeSuffix +
		` AND hit.fragment_kind='title'` +
		` UNION ALL ` +
		sqlVisiblePanoramaViewsBase +
		` UNION ALL ` +
		sqlVisibleMetricBoardsMemberHead + `(scope.id IS NOT NULL OR member.member_id IS NOT NULL) AND ` + sqlMetricBoardMemberVisibility +
		` AND hit.fragment_kind='title'` +
		sqlRecentSelectPrefix + fieldTime + sqlRecentSelectSuffix

	rows, err := scope.Transaction().QueryContext(ctx, statement, scope.TenantID(), scope.Subject().MemberID(), recentSearchLimit)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanRecentSearchItem)
}

func scanRecentSearchItem(row platformdb.RowScanner) (searchquery.RecentSearchItem, error) {
	item := searchquery.RecentSearchItem{}
	if err := row.Scan(&item.Kind, &item.ID, &item.ProjectID, &item.SpaceID, &item.OwnerKind, &item.OwnerID,
		&item.Title, &item.TypeID, &item.Status, &item.StatusCategory, &item.Archived,
		&item.CreatedAt, &item.UpdatedAt, &item.AccessedAt, &item.DisplayCode); err != nil {
		return searchquery.RecentSearchItem{}, err
	}
	item.CreatedAt, item.UpdatedAt, item.AccessedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC(), item.AccessedAt.UTC()
	item.APIPath = item.ResourceAPIPath(false)
	item.MatchedScopes = []string{}
	item.Snippet.Highlights = []searchquery.SearchHighlight{}
	return item, nil
}
