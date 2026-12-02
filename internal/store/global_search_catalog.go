package store

import "strings"

func (q *globalSearchSQL) catalogRows(category string) string {
	switch category {
	case SearchProjects:
		return q.selectCatalogRows(searchCatalogObject{
			table: "p", projectID: "p.id", spaceID: "p.space_id",
			ownerKind: "''", ownerID: "''", title: "p.name",
		}, `
		JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=(scope.tenant_id,scope.id)
		WHERE hit.object_kind='project' AND hit.object_id=p.id`)
	case SearchViews:
		rows := q.projectViewCatalogRows(false)
		if !q.application && len(q.input.ProjectIDs) == 0 {
			rows += " UNION ALL " + q.panoramaCatalogRows(false)
		}
		return rows
	case SearchCharts:
		rows := []string{q.projectViewCatalogRows(true), q.metricBoardCatalogRows(false), q.metricBoardCatalogRows(true)}
		if len(q.input.ProjectIDs) == 0 {
			rows = append(rows, q.panoramaCatalogRows(true))
		}
		return strings.Join(rows, " UNION ALL ")
	}
	return ""
}

type searchCatalogObject struct {
	table, projectID, spaceID string
	ownerKind, ownerID, title string
}

func (q *globalSearchSQL) selectCatalogRows(object searchCatalogObject, joinsAndWhere string) string {
	created := "COALESCE(" + object.table + ".created_at," + object.table + ".updated_at,'epoch'::timestamptz)"
	updated := "COALESCE(" + object.table + ".updated_at," + object.table + ".created_at,'epoch'::timestamptz)"
	return `SELECT hit.object_kind,hit.object_id,` + object.projectID + `,` + object.spaceID + `,` +
		object.ownerKind + `::text,` + object.ownerID + `::text,` + object.title + `,
		''::text,''::text,''::text,false,` + created + `,` + updated + `,
		hit.fragment_kind,hit.fragment_id,hit.score,hit.direct,COALESCE(hit.project_id,'')
		FROM matched_search_fragments hit ` + joinsAndWhere +
		` AND hit.fragment_kind='title'` + q.dateFilter(created, updated)
}

func (q *globalSearchSQL) projectViewCatalogRows(chart bool) string {
	object := searchCatalogObject{
		table: "project_views", projectID: "scope.id", spaceID: "scope.space_id",
		ownerKind: "'project'", ownerID: "scope.id", title: "project_views.settings->>'name'",
	}
	joins := `JOIN search_projects scope ON (scope.tenant_id,scope.id)=(hit.tenant_id,hit.project_id)`
	match := "hit.object_kind='view'"
	if chart {
		object.table, object.ownerKind, object.ownerID, object.title = "chart", "'project_view'", "project_views.id", "chart.name"
		match = "hit.object_kind='chart'"
		joins += `
		JOIN metric_charts chart ON chart.tenant_id=scope.tenant_id AND chart.project_id=scope.id
			AND chart.id=` + searchCatalogUUID("chart") + `
			AND chart.owner_kind='project_view' AND chart.deleted_at IS NULL
		JOIN project_views ON (project_views.tenant_id,project_views.project_id,project_views.id)
			=(chart.tenant_id,chart.project_id,chart.project_view_id)`
	} else {
		joins += `
		JOIN project_views ON (project_views.tenant_id,project_views.project_id,project_views.id)
			=(scope.tenant_id,scope.id,hit.object_id)`
	}
	visible := applicationProjectViewVisibilitySQL
	if !q.application {
		joins += projectViewGrantJoinSQL(q.member)
		visible = savedViewAccessibleSQL(q.member, "scope.admin") + " AND " + savedViewTypeVisibleSQL(q.member, "scope.admin")
	}
	return q.selectCatalogRows(object, joins+" WHERE "+match+" AND "+visible)
}

func (q *globalSearchSQL) panoramaCatalogRows(chart bool) string {
	object := searchCatalogObject{
		table: "v", projectID: "''::text", spaceID: "v.space_id",
		ownerKind: "'space'", ownerID: "v.space_id", title: "v.settings->>'name'",
	}
	joins := `JOIN panorama_views v ON (v.tenant_id,v.id)=(hit.tenant_id,hit.object_id)`
	match := "hit.object_kind='view'"
	if chart {
		object.table, object.ownerKind, object.ownerID, object.title = "chart", "'panorama_view'", "v.id", "chart.name"
		match = "hit.object_kind='chart'"
		joins = `JOIN metric_charts chart ON chart.tenant_id=hit.tenant_id
			AND chart.id=` + searchCatalogUUID("chart") + `
			AND chart.owner_kind='panorama_view' AND chart.deleted_at IS NULL
		JOIN panorama_views v ON (v.tenant_id,v.id)=(chart.tenant_id,chart.panorama_view_id)`
	}
	var visible string
	if q.application {
		joins += ` JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)`
		// Resolve the saved chart's published dependencies in the unfiltered
		// grant scope. Editing the host cannot change the chart's discovery.
		const published = `chart.query_definition->'panoramaPublication'`
		visible = applicationPanoramaMetricVisibilitySQL + ` AND jsonb_typeof(` + published + `)='object' AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(COALESCE(NULLIF(` + published + `->'sources','null'::jsonb),'[]'::jsonb)) source(item)
			WHERE NOT EXISTS (SELECT 1 FROM search_authorized_projects granted
				JOIN entity_types kind ON (kind.tenant_id,kind.project_id)=(granted.tenant_id,granted.id)
				WHERE (granted.tenant_id,granted.id,kind.id)=(v.tenant_id,source.item->>'projectId',source.item->>'typeId')
					AND cardinality(kind.read_group_ids)=0)
		)`
	} else {
		joins += panoramaViewMemberJoinsSQL(q.member)
		visible = panoramaViewVisibilitySQL(q.member)
	}
	return q.selectCatalogRows(object, joins+" WHERE "+match+" AND hit.project_id IS NULL AND "+visible+q.catalogSpaceFilter("v.space_id"))
}

func (q *globalSearchSQL) metricBoardCatalogRows(chart bool) string {
	object := searchCatalogObject{
		table: "b", projectID: "COALESCE(b.project_id,'')", spaceID: "b.space_id", title: "b.name",
		ownerKind: "CASE WHEN b.project_id IS NULL THEN 'space' ELSE 'project' END",
		ownerID:   "COALESCE(b.project_id,b.space_id)",
	}
	joins := `JOIN metric_boards b ON b.tenant_id=hit.tenant_id AND b.id=` + searchCatalogUUID("dashboard") + `
		AND b.project_id IS NOT DISTINCT FROM hit.project_id`
	match := "hit.object_kind='dashboard'"
	if chart {
		object.table, object.ownerKind, object.ownerID, object.title = "chart", "'metric_board'", "b.id", "chart.name"
		match = "hit.object_kind='chart' AND hit.project_id IS NULL"
		joins = `JOIN metric_charts chart ON chart.tenant_id=hit.tenant_id
			AND chart.id=` + searchCatalogUUID("chart") + `
			AND chart.owner_kind='metric_board' AND chart.deleted_at IS NULL
		JOIN metric_boards b ON (b.tenant_id,b.id)=(chart.tenant_id,chart.metric_board_id)`
	}
	const owningProject = ` JOIN search_projects scope ON (scope.tenant_id,scope.id,scope.space_id)=(b.tenant_id,b.project_id,b.space_id)`
	admin := "scope.admin"
	if !q.application && len(q.input.ProjectIDs) == 0 {
		joins += ` LEFT` + owningProject + `
		LEFT JOIN active_spaces space ON b.project_id IS NULL AND (space.tenant_id,space.id)=(b.tenant_id,b.space_id)
		LEFT JOIN space_effective_members member ON (member.tenant_id,member.space_id,member.member_id)=(space.tenant_id,space.id,` + q.member + `)`
		match += ` AND (scope.id IS NOT NULL OR member.member_id IS NOT NULL)`
		admin = "COALESCE(scope.admin,member.role='admin',false)"
	} else {
		joins += owningProject
	}
	joins += metricBoardGrantJoinSQL(q.member)
	visible := metricBoardVisibilitySQL(q.member, admin)
	return q.selectCatalogRows(object, joins+" WHERE "+match+" AND "+visible+q.catalogSpaceFilter("b.space_id"))
}

func (q *globalSearchSQL) catalogSpaceFilter(column string) string {
	if len(q.input.SpaceIDs) == 0 {
		return ""
	}
	return " AND " + column + "=ANY(" + q.bind(q.input.SpaceIDs) + "::text[])"
}

// Planner join ordering can evaluate this expression before the branch WHERE.
// Only the matching typed identity is eligible for a UUID cast.
func searchCatalogUUID(kind string) string {
	return "CASE WHEN hit.object_kind='" + kind + "' AND pg_input_is_valid(hit.object_id,'uuid') THEN hit.object_id::uuid END"
}
