package store

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type relatedViewSQL struct {
	anchor         crossSpaceLinkReadAnchor
	cte            string
	member         string
	args           []any
	peerTable      string
	localLinkTable string
	crossLinkTable string
}

func newRelatedViewSQL(anchor crossSpaceLinkReadAnchor) relatedViewSQL {
	projects, identity, member := crossSpaceAccessibleProjects(anchor.access.actor)
	return relatedViewSQL{anchor: anchor, cte: "WITH " + projects, member: member, args: []any{anchor.access.actor.TenantID, identity}, peerTable: "records"}
}

func (query *relatedViewSQL) bind(value any) string {
	query.args = append(query.args, value)
	return "$" + strconv.Itoa(len(query.args))
}

func (query *relatedViewSQL) candidates(sources []detailRelatedSource, targets []RelatedViewAttachTarget) (string, error) {
	var targetScope string
	if len(sources) != 0 && len(targets) != 0 {
		projects := make([]string, len(targets))
		records := make([]string, len(targets))
		for i, target := range targets {
			projects[i], records[i] = target.ProjectID, target.RecordID
		}
		targetScope = " AND (r.project_id,r.id) IN (SELECT * FROM unnest(" + query.bind(projects) + "::text[]," + query.bind(records) + "::uuid[]))"
	}
	parts := make([]string, 0, len(sources))
	for i, source := range sources {
		sourceID := query.bind(source.id)
		projection := `SELECT r.project_id,r.id,r.created_at,` + sourceID + `::text AS source_id,` + strconv.Itoa(i) + ` AS source_order`
		from, err := query.sourceFrom(source)
		if err != nil {
			return "", err
		}
		parts = append(parts, projection+from+targetScope)
	}
	if len(parts) == 0 {
		parts = append(parts, `SELECT NULL::text AS project_id,NULL::uuid AS id,NULL::timestamptz AS created_at,
			NULL::text AS source_id,0 AS source_order WHERE FALSE`)
	}
	return query.cte + ", candidate_links AS (" + strings.Join(parts, " UNION ALL ") + ")", nil
}

func (query *relatedViewSQL) sourceFrom(source detailRelatedSource) (string, error) {
	anchor := query.anchor
	if cross := source.cross; cross != nil {
		from := parameterizedCrossSpaceLinkReadFrom(query.member, crossSpaceLinkReadParameters{
			tenant: "$1", project: query.bind(anchor.ProjectID), anchor: query.bind(anchor.ID),
			workflow: query.bind(anchor.flowKey), relation: query.bind(cross.selection.relationID),
			direction: query.bind(cross.selection.direction), peerTable: query.peerTable, linkTable: query.crossLinkTable,
		})
		clause, err := crossSpaceRelatedViewReadScope(cross.source, query.member, query.bind)
		return from + clause, err
	}
	return source.local.detailReadFrom(recordLinkReadParameters{
		tenant: "$1", project: query.bind(anchor.ProjectID), member: query.bind(anchor.access.memberID()), admin: query.bind(anchor.access.admin),
		peerTable: query.peerTable, linkTable: query.localLinkTable,
	}, anchor.ID, query.bind)
}

type relatedViewMappingParams struct {
	sources []string
	columns []string
	fields  []string
	keys    []string
	kinds   []string
}

func (query *relatedViewSQL) mappings(definitions []ProjectRelatedViewColumn) string {
	var params relatedViewMappingParams
	for _, column := range definitions {
		for _, mapping := range column.Mappings {
			params.sources = append(params.sources, mapping.SourceID)
			params.columns = append(params.columns, column.ID)
			params.fields = append(params.fields, mapping.FieldID)
			params.keys = append(params.keys, mapping.FieldKey)
			params.kinds = append(params.kinds, column.FieldKind)
		}
	}
	args := []string{query.bind(params.sources), query.bind(params.columns), query.bind(params.fields), query.bind(params.keys), query.bind(params.kinds)}
	for i := range args {
		args[i] += "::text[]"
	}
	return `, column_mappings AS (SELECT * FROM unnest(` + strings.Join(args, ",") +
		`) AS mapping(source_id,column_id,field_id,field_key,field_kind))`
}

const relatedViewMappingJoin = ` JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id) = (r.tenant_id,r.project_id,r.type_id)
	AND field.kind = mapping.field_kind
	AND ((mapping.field_id <> '' AND field.id = mapping.field_id) OR (mapping.field_key <> '' AND field.key = mapping.field_key))`

func discoverRelatedViewOperationColumns(ctx context.Context, query relatedViewSQL, candidates string,
	definitions []ProjectRelatedViewColumn, hasSources bool) ([]RecordRelatedViewColumn, error) {
	readable := make(map[string]bool)
	if hasSources && slices.ContainsFunc(definitions, func(column ProjectRelatedViewColumn) bool { return len(column.Mappings) != 0 }) {
		mappings := query.mappings(definitions)
		ids, err := queryRows(ctx, query.anchor.access.tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, candidates+mappings+`
			SELECT wanted.column_id FROM (SELECT DISTINCT column_id FROM column_mappings) wanted
			CROSS JOIN LATERAL (SELECT 1
				FROM candidate_links linked
				JOIN records r ON (r.tenant_id,r.project_id,r.id) = ($1,linked.project_id,linked.id)
				JOIN accessible_projects project ON project.id = linked.project_id
				JOIN column_mappings mapping ON (mapping.source_id,mapping.column_id) = (linked.source_id,wanted.column_id)`+relatedViewMappingJoin+`
				WHERE `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref(query.member), authzsql.Ref("project.admin"))+` LIMIT 1) available`, query.args...)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			readable[id] = true
		}
	}
	available := make([]RecordRelatedViewColumn, 0, len(definitions))
	for i, column := range definitions {
		if column.Kind != "field" || readable[column.ID] {
			available = append(available, relatedViewColumnDescriptor(column, i))
		}
	}
	return available, nil
}

func relatedViewBuiltinValue(column string) string {
	switch column {
	case "title":
		return "r.title"
	case "status":
		return `COALESCE(NULLIF(` + recordLinkStatusLabelSQL + `, ''), r.status)`
	case "type":
		return "kind.name"
	default:
		return "project.name"
	}
}

func (query *relatedViewSQL) mappedCandidates(candidates string, columns []relatedViewOperationColumn,
	definitions []ProjectRelatedViewColumn) string {
	for _, column := range columns {
		if column.mapped {
			candidates += query.mappings(definitions)
			break
		}
	}
	projection := make([]string, 0, len(columns)*3)
	joins := make([]string, 0, len(columns))
	for _, column := range columns {
		if !column.mapped {
			value := "to_jsonb(" + relatedViewBuiltinValue(column.id) + ")"
			projection = append(projection, "TRUE AS "+column.readable(), value+" AS "+column.raw(), value+" AS "+column.value())
			continue
		}
		alias := column.alias
		joins = append(joins, ` LEFT JOIN LATERAL (
			SELECT field.tenant_id,field.project_id,field.type_id,field.id,r.attributes->field.id AS raw
			FROM column_mappings mapping `+relatedViewMappingJoin+`
			WHERE mapping.column_id = `+query.bind(column.id)+`
			AND mapping.source_id = ANY(linked.source_ids)
			AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref(query.member), authzsql.Ref("project.admin"))+`
			ORDER BY array_position(linked.source_ids,mapping.source_id) LIMIT 1
		) `+alias+` ON TRUE`)
		projection = append(projection, alias+".id IS NOT NULL AS "+column.readable(), alias+".raw AS "+column.raw(),
			relatedOperationChoiceValue(column.kind, alias)+" AS "+column.value())
	}
	return candidates + `, linked AS (
		SELECT project_id,id,created_at,array_agg(source_id ORDER BY source_order) AS source_ids
		FROM candidate_links GROUP BY project_id,id,created_at
	), mapped_values AS (
		SELECT linked.*,` + strings.Join(projection, ",") + `
		FROM linked
		JOIN ` + query.peerTable + ` r ON (r.tenant_id,r.project_id,r.id) = ($1,linked.project_id,linked.id)
		JOIN accessible_projects project ON project.id = linked.project_id
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = (r.tenant_id,r.project_id,r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision) = (r.tenant_id,r.project_id,r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key) =
			(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)` + strings.Join(joins, "") + `
	)`
}

func relatedOperationChoiceValue(kind, field string) string {
	raw := field + ".raw"
	switch kind {
	case "select":
		return relatedSelectLabelSQL(field, raw)
	case "multi_select":
		return relatedMultiSelectLabelsSQL(field, raw)
	default:
		return raw
	}
}
