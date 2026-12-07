package store

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type detailRelatedSource struct {
	id    string
	local *recordLinkView
	cross *crossSpaceResolvedRelatedView
}

func resolveDetailRelatedSources(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView) ([]detailRelatedSource, string, error) {
	stamp := []string{view.formID, strconv.FormatInt(anchor.configRevision, 10), string(view.anchorRevision), strconv.FormatBool(anchor.access.admin)}
	if view.anchorOperandState != "" {
		stamp = append(stamp, view.anchorOperandState)
	}
	sources := make([]detailRelatedSource, 0, len(view.definition.Sources))
	peerStamps := make(map[[3]string]string)
	for _, source := range view.definition.Sources {
		resolved := detailRelatedSource{id: source.ID}
		stamp = append(stamp, source.ID)
		switch {
		case source.TypeID != "":
			local, err := projectLocalDetailReadScope(view, source, source.TypeID)
			if err != nil {
				return nil, "", err
			}
			resolved.local = local
		case source.CrossSpaceFieldID == "":
			local, err := projectConfiguredLocalLinkView(view, source)
			if err != nil {
				return nil, "", err
			}
			resolved.local = local
		default:
			cross, err := resolveConfiguredCrossSpaceRelatedView(ctx, anchor, view, source)
			if err != nil {
				return nil, "", err
			}
			stamp = append(stamp, strconv.FormatInt(cross.bindingRevision, 10), cross.relation.ID,
				strconv.FormatInt(cross.relation.Revision, 10), cross.selection.direction)
			if cross.selection.relationID == "" {
				continue
			}
			peer := cross.peer
			key := [3]string{peer.SpaceID, peer.TypeID, peer.ProjectID}
			if _, exists := peerStamps[key]; !exists {
				fingerprint, err := detailRelatedPeerProjectStamp(ctx, anchor.access, peer)
				if err != nil {
					return nil, "", err
				}
				peerStamps[key] = fingerprint
			}
			stamp = append(stamp, peerStamps[key])
			resolved.cross = &cross
		}
		sources = append(sources, resolved)
	}
	raw, err := json.Marshal(stamp)
	if err != nil {
		return nil, "", err
	}
	return sources, recordQueryChecksum(raw), nil
}

func detailRelatedPeerProjectStamp(ctx context.Context, access recordAccess, peer CrossSpaceRelationEndpoint) (string, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(access.actor)
	var stamp string
	err := access.tx.QueryRowContext(ctx, `WITH `+projects+` SELECT COALESCE(md5(jsonb_agg(
		jsonb_build_array(p.id,p.current_config_revision,p.admin) ORDER BY p.id COLLATE "C")::text), '')
		FROM accessible_projects p
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = ($1,p.id,$4)
		WHERE p.space_id = $3 AND p.id = $5`,
		access.actor.TenantID, identity, peer.SpaceID, peer.TypeID, peer.ProjectID).Scan(&stamp)
	return stamp, err
}

func (view *recordLinkView) detailReadFrom(params recordLinkReadParameters, anchorID string, bind func(any) string) (string, error) {
	var from string
	if view.source.TypeID != "" {
		peerTable := params.peerTable
		if peerTable == "" {
			peerTable = "records"
		}
		from = ` FROM ` + peerTable + ` r WHERE r.tenant_id = ` + params.tenant + ` AND r.project_id = ` + params.project +
			` AND r.type_id = ` + bind(view.source.TypeID) + ` AND r.archived_at IS NULL AND ` +
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref(params.member), authzsql.Ref(params.admin), authzsql.NotDeleted)
	} else {
		sourceAlias, targetAlias, anchorColumn := "r", "anchor", "target_id"
		if view.source.Direction == recordLinkOutbound {
			sourceAlias, targetAlias, anchorColumn = "anchor", "r", "source_id"
		}
		params.anchor = bind(anchorID)
		from = parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn, params) +
			" AND l.relation_id = " + bind(view.source.RelationID)
	}
	filter, err := view.filterPredicateWithReadAccess(bind, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Ref(params.member), authzsql.Ref(params.admin)))
	return from + filter, err
}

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
