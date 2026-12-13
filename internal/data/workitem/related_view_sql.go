package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type relatedViewSourceBatch struct {
	ltSourceIDs     []string
	ltOrders        []int
	ltTypeIDs       []string
	ltWorkflowJSONs []any
	ltFilterJSONs   []any

	lrSourceIDs     []string
	lrOrders        []int
	lrRelationIDs   []string
	lrOutbounds     []bool
	lrWorkflowJSONs []any
	lrFilterJSONs   []any

	csSourceIDs     []string
	csOrders        []int
	csRelationIDs   []string
	csDirections    []string
	csWorkflowJSONs []any
	csFilterJSONs   []any

	targetProjectIDs []string
	targetRecordIDs  []string

	mapSources []string
	mapColumns []string
	mapFields  []string
	mapChoices []any
	mapKinds   []string
}

func workflowIDsJSONParam(ids []string) (any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

func buildRelatedViewSourceBatch(sources []detailRelatedSource, targets []workitembiz.RelatedViewAttachTarget, definitions []configmodel.ProjectRelatedViewColumn,
	bindings viewsmodel.RelatedViewBindings,
) (relatedViewSourceBatch, error) {
	var batch relatedViewSourceBatch
	for i, source := range sources {
		if cross := source.cross; cross != nil {
			wfJSON, err := workflowIDsJSONParam(cross.source.WorkflowIDs)
			if err != nil {
				return relatedViewSourceBatch{}, err
			}
			fJSON, err := compilePortableFilterNodes(cross.source.CrossSpaceFilter)
			if err != nil {
				return relatedViewSourceBatch{}, err
			}
			batch.csSourceIDs = append(batch.csSourceIDs, source.id)
			batch.csOrders = append(batch.csOrders, i)
			batch.csRelationIDs = append(batch.csRelationIDs, cross.selection.relationID)
			batch.csDirections = append(batch.csDirections, cross.selection.direction)
			batch.csWorkflowJSONs = append(batch.csWorkflowJSONs, wfJSON)
			batch.csFilterJSONs = append(batch.csFilterJSONs, fJSON)
			continue
		}
		local := source.local
		wfJSON, err := workflowIDsJSONParam(local.source.WorkflowIDs)
		if err != nil {
			return relatedViewSourceBatch{}, err
		}
		fJSON, err := compileLocalFilterNodes(local.source.Filter, local.fields)
		if err != nil {
			return relatedViewSourceBatch{}, err
		}
		if local.source.TypeID != "" {
			batch.ltSourceIDs = append(batch.ltSourceIDs, source.id)
			batch.ltOrders = append(batch.ltOrders, i)
			batch.ltTypeIDs = append(batch.ltTypeIDs, local.source.TypeID)
			batch.ltWorkflowJSONs = append(batch.ltWorkflowJSONs, wfJSON)
			batch.ltFilterJSONs = append(batch.ltFilterJSONs, fJSON)
		} else {
			batch.lrSourceIDs = append(batch.lrSourceIDs, source.id)
			batch.lrOrders = append(batch.lrOrders, i)
			batch.lrRelationIDs = append(batch.lrRelationIDs, local.source.RelationID)
			batch.lrOutbounds = append(batch.lrOutbounds, local.source.Direction == recordLinkOutbound)
			batch.lrWorkflowJSONs = append(batch.lrWorkflowJSONs, wfJSON)
			batch.lrFilterJSONs = append(batch.lrFilterJSONs, fJSON)
		}
	}
	if len(sources) != 0 && len(targets) != 0 {
		batch.targetProjectIDs = make([]string, len(targets))
		batch.targetRecordIDs = make([]string, len(targets))
		for i, target := range targets {
			batch.targetProjectIDs[i], batch.targetRecordIDs[i] = target.ProjectID, target.RecordID
		}
	}
	for _, column := range definitions {
		for _, mapping := range column.Mappings {
			batch.mapSources = append(batch.mapSources, mapping.SourceID)
			batch.mapColumns = append(batch.mapColumns, column.ID)
			batch.mapFields = append(batch.mapFields, mapping.FieldID)
			var choices any
			if bound, ok := bindings[mapping.SourceID][column.ID]; ok {
				raw, err := json.Marshal(bound.Options)
				if err != nil {
					return relatedViewSourceBatch{}, err
				}
				choices = string(raw)
			}
			batch.mapChoices = append(batch.mapChoices, choices)
			batch.mapKinds = append(batch.mapKinds, column.FieldKind)
		}
	}
	return batch, nil
}

func (batch relatedViewSourceBatch) baseArgs(anchor crossSpaceLinkReadAnchor) []any {
	identity := anchor.access.actor.MemberID()
	if anchor.access.actor.IsApplication() {
		identity = anchor.access.actor.InstallationID()
	}
	return []any{
		anchor.access.actor.TenantID(), identity,
		anchor.ProjectID, anchor.ID, anchor.access.memberID(), anchor.access.admin, anchor.flowKey,
		batch.ltSourceIDs, batch.ltOrders, batch.ltTypeIDs, batch.ltWorkflowJSONs, batch.ltFilterJSONs,
		batch.lrSourceIDs, batch.lrOrders, batch.lrRelationIDs, batch.lrOutbounds, batch.lrWorkflowJSONs, batch.lrFilterJSONs,
		batch.csSourceIDs, batch.csOrders, batch.csRelationIDs, batch.csDirections, batch.csWorkflowJSONs, batch.csFilterJSONs,
		batch.targetProjectIDs, batch.targetRecordIDs,
		batch.mapSources, batch.mapColumns, batch.mapFields, batch.mapChoices, batch.mapKinds,
	}
}

const (
	sqlRelatedViewCommonSourcesCTEs = `, local_type_sources AS (
		SELECT * FROM unnest($8::text[], $9::integer[], $10::text[], $11::jsonb[], $12::jsonb[])
			AS s(source_id, source_order, type_id, workflow_ids, filter_nodes)
	), local_rel_sources AS (
		SELECT * FROM unnest($13::text[], $14::integer[], $15::text[], $16::boolean[], $17::jsonb[], $18::jsonb[])
			AS s(source_id, source_order, relation_id, outbound, workflow_ids, filter_nodes)
	), cross_sources AS (
		SELECT * FROM unnest($19::text[], $20::integer[], $21::text[], $22::text[], $23::jsonb[], $24::jsonb[])
			AS s(source_id, source_order, relation_id, direction, workflow_ids, portable_nodes)
	), target_filter AS (
		SELECT * FROM unnest($25::text[], $26::uuid[]) AS t(project_id, id)
	), column_mappings AS (
		SELECT * FROM unnest($27::text[], $28::text[], $29::text[], $30::jsonb[], $31::text[])
			AS mapping(source_id, column_id, field_id, bound_options, field_kind)
	)`

	sqlRelatedViewTargetScopeClause = ` AND (COALESCE(cardinality($25::text[]), 0) = 0 OR EXISTS (
		SELECT 1 FROM target_filter tf WHERE tf.project_id = r.project_id AND tf.id = r.id))`

	sqlRelatedViewWorkflowClause = ` AND (s.workflow_ids IS NULL OR s.workflow_ids ? r.flow_key)`

	sqlRelatedViewProspectiveCTEs = `, candidate_window AS (
		SELECT * FROM unnest($33::text[], $34::uuid[], $35::text[])
			AS wanted(project_id, id, patch)
	), prospective_records AS MATERIALIZED (
		SELECT (CASE WHEN wanted.patch = '' THEN r ELSE jsonb_populate_record(r,
			jsonb_build_object('attributes', COALESCE((SELECT jsonb_object_agg(entry.key, entry.value)
				FROM jsonb_each(COALESCE(r.attributes, '{}'::jsonb) || wanted.patch::jsonb) AS entry(key, value)
				WHERE entry.value <> 'null'::jsonb), '{}'::jsonb))) END).*
		FROM candidate_window wanted
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, wanted.project_id, wanted.id)
	), prospective_local_links AS NOT MATERIALIZED (
		SELECT tenant_id, project_id, relation_id, source_type_id, source_id, target_type_id, target_id
		FROM record_links WHERE (tenant_id, project_id) = ($1, $3)
		  AND (source_id = $4 OR target_id = $4)
		UNION ALL
		SELECT r.tenant_id, r.project_id, $38::text,
			CASE WHEN $39::boolean THEN $36::text ELSE r.type_id END,
			CASE WHEN $39::boolean THEN $4::uuid ELSE r.id END,
			CASE WHEN $39::boolean THEN r.type_id ELSE $36::text END,
			CASE WHEN $39::boolean THEN r.id ELSE $4::uuid END
		FROM prospective_records r WHERE NOT $37::boolean AND r.project_id = $3
	), prospective_cross_links AS NOT MATERIALIZED (
		SELECT tenant_id, relation_id, source_project_id, source_type_id, source_record_id, target_project_id, target_type_id, target_record_id
		FROM cross_space_record_links WHERE tenant_id = $1
		  AND ((source_project_id, source_record_id) = ($3, $4)
			OR (target_project_id, target_record_id) = ($3, $4))
		UNION ALL
		SELECT r.tenant_id, $38::text,
			CASE WHEN $39::boolean THEN $3::text ELSE r.project_id END,
			CASE WHEN $39::boolean THEN $36::text ELSE r.type_id END,
			CASE WHEN $39::boolean THEN $4::uuid ELSE r.id END,
			CASE WHEN $39::boolean THEN r.project_id ELSE $3::text END,
			CASE WHEN $39::boolean THEN r.type_id ELSE $36::text END,
			CASE WHEN $39::boolean THEN r.id ELSE $4::uuid END
		FROM prospective_records r WHERE $37::boolean
	)`

	sqlRelatedViewLinkedCTE = `, linked AS (
		SELECT project_id, id, created_at, array_agg(source_id ORDER BY source_order) AS source_ids
		FROM candidate_links GROUP BY project_id, id, created_at
	)`

	// Maps a single column (either builtin or field) onto a JSONB value for sort/group.
	sqlRelatedViewSelectChoiceExprGF = `(SELECT to_jsonb(po.label) FROM field_options po
		WHERE (po.tenant_id, po.project_id, po.type_id, po.field_id) = (gf.tenant_id, gf.project_id, gf.type_id, gf.id)
		  AND jsonb_typeof(gf.raw) = 'string' AND po.id = (gf.raw #>> '{}'))`

	sqlRelatedViewMultiSelectChoiceExprGF = `CASE WHEN jsonb_typeof(gf.raw) = 'array' THEN (
		SELECT CASE WHEN count(po.id) = count(*) THEN
			COALESCE(jsonb_agg(po.label ORDER BY sel.ordinality), '[]'::jsonb) END
		FROM jsonb_array_elements(gf.raw) WITH ORDINALITY sel(value, ordinality)
		LEFT JOIN field_options po ON
			(po.tenant_id, po.project_id, po.type_id, po.field_id) = (gf.tenant_id, gf.project_id, gf.type_id, gf.id)
			AND jsonb_typeof(sel.value) = 'string' AND po.id = (sel.value #>> '{}')
	) END`

	sqlRelatedViewSelectChoiceExprSF = `(SELECT to_jsonb(po.label) FROM field_options po
		WHERE (po.tenant_id, po.project_id, po.type_id, po.field_id) = (sf.tenant_id, sf.project_id, sf.type_id, sf.id)
		  AND jsonb_typeof(sf.raw) = 'string' AND po.id = (sf.raw #>> '{}'))`

	sqlRelatedViewMultiSelectChoiceExprSF = `CASE WHEN jsonb_typeof(sf.raw) = 'array' THEN (
		SELECT CASE WHEN count(po.id) = count(*) THEN
			COALESCE(jsonb_agg(po.label ORDER BY sel.ordinality), '[]'::jsonb) END
		FROM jsonb_array_elements(sf.raw) WITH ORDINALITY sel(value, ordinality)
		LEFT JOIN field_options po ON
			(po.tenant_id, po.project_id, po.type_id, po.field_id) = (sf.tenant_id, sf.project_id, sf.type_id, sf.id)
			AND jsonb_typeof(sel.value) = 'string' AND po.id = (sel.value #>> '{}')
	) END`

	sqlRelatedViewOpMappedKeysLateral = `CROSS JOIN LATERAL (
		SELECT
			CASE WHEN $33::text = '' THEN NULL::jsonb
			WHEN NOT $34::boolean THEN to_jsonb(CASE $33::text
				WHEN 'title' THEN r.title
				WHEN 'status' THEN COALESCE(NULLIF(` + recordLinkStatusLabelSQL + `, ''), r.status)
				WHEN 'type' THEN kind.name
				ELSE project.name END)
			WHEN $35::text = 'select' THEN ` + sqlRelatedViewSelectChoiceExprGF + `
			WHEN $35::text = 'multi_select' THEN ` + sqlRelatedViewMultiSelectChoiceExprGF + `
			ELSE gf.raw END AS gval,
			CASE WHEN $36::text = '' THEN NULL::jsonb
			WHEN NOT $37::boolean THEN to_jsonb(CASE $36::text
				WHEN 'title' THEN r.title
				WHEN 'status' THEN COALESCE(NULLIF(` + recordLinkStatusLabelSQL + `, ''), r.status)
				WHEN 'type' THEN kind.name
				ELSE project.name END)
			WHEN $38::text = 'select' THEN ` + sqlRelatedViewSelectChoiceExprSF + `
			WHEN $38::text = 'multi_select' THEN ` + sqlRelatedViewMultiSelectChoiceExprSF + `
			ELSE sf.raw END AS sval
	) op_vals
	CROSS JOIN LATERAL (
		SELECT
			CASE WHEN $33::text = '' OR op_vals.gval IS NULL THEN NULL::text
			WHEN $35::text IN ('number', 'percentage', 'boolean') THEN NULL::text
			WHEN $35::text IN ('multi_select', 'tags') THEN
				CASE WHEN jsonb_typeof(op_vals.gval) = 'array' AND op_vals.gval <> '[]'::jsonb THEN op_vals.gval::text END
			WHEN $35::text = 'date_range' THEN
				CASE WHEN jsonb_typeof(op_vals.gval) = 'object' THEN (op_vals.gval->>'startDate') || '/' || (op_vals.gval->>'endDate') END
			ELSE CASE WHEN jsonb_typeof(op_vals.gval) = 'string' THEN NULLIF(op_vals.gval #>> '{}', '') END
			END COLLATE "C" AS group_text,
			CASE WHEN $35::text IN ('number', 'percentage') AND jsonb_typeof(op_vals.gval) = 'number'
				THEN (op_vals.gval #>> '{}')::numeric END AS group_num,
			CASE WHEN $35::text = 'boolean' AND jsonb_typeof(op_vals.gval) = 'boolean'
				THEN (op_vals.gval #>> '{}')::boolean END AS group_bool,
			CASE WHEN $33::text = '' OR op_vals.gval IS NULL THEN ''::text
			WHEN $35::text IN ('multi_select', 'tags') THEN
				COALESCE((SELECT string_agg(val, '、' ORDER BY ord)
					FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(op_vals.gval) = 'array' THEN op_vals.gval ELSE '[]'::jsonb END) WITH ORDINALITY AS t(val, ord)), '')
			WHEN $35::text = 'date_range' THEN
				COALESCE((op_vals.gval->>'startDate') || ' – ' || (op_vals.gval->>'endDate'), '')
			WHEN $35::text IN ('number', 'percentage') THEN
				CASE WHEN jsonb_typeof(op_vals.gval) = 'number' THEN COALESCE(trim_scale((op_vals.gval #>> '{}')::numeric)::text, '') ELSE '' END
			WHEN $35::text = 'boolean' THEN
				CASE WHEN jsonb_typeof(op_vals.gval) = 'boolean' THEN COALESCE(((op_vals.gval #>> '{}')::boolean)::text, '') ELSE '' END
			ELSE CASE WHEN jsonb_typeof(op_vals.gval) = 'string' THEN COALESCE(NULLIF(op_vals.gval #>> '{}', ''), '') ELSE '' END
			END AS group_label,
			CASE WHEN $36::text = '' OR op_vals.sval IS NULL THEN NULL::text
			WHEN $38::text IN ('number', 'percentage', 'boolean') THEN NULL::text
			WHEN $38::text IN ('multi_select', 'tags') THEN
				CASE WHEN jsonb_typeof(op_vals.sval) = 'array' AND op_vals.sval <> '[]'::jsonb THEN op_vals.sval::text END
			WHEN $38::text = 'date_range' THEN
				CASE WHEN jsonb_typeof(op_vals.sval) = 'object' THEN (op_vals.sval->>'startDate') || '/' || (op_vals.sval->>'endDate') END
			ELSE CASE WHEN jsonb_typeof(op_vals.sval) = 'string' THEN NULLIF(op_vals.sval #>> '{}', '') END
			END COLLATE "C" AS sort_text,
			CASE WHEN $38::text IN ('number', 'percentage') AND jsonb_typeof(op_vals.sval) = 'number'
				THEN (op_vals.sval #>> '{}')::numeric END AS sort_num,
			CASE WHEN $38::text = 'boolean' AND jsonb_typeof(op_vals.sval) = 'boolean'
				THEN (op_vals.sval #>> '{}')::boolean END AS sort_bool
	) op_keys`

	sqlRelatedViewOpBaseAfter = `(c.created_at, c.project_id COLLATE "C", c.id) < ($41::timestamptz, $42::text COLLATE "C", $43::uuid)`

	sqlRelatedViewOpSortAfter = `(
		CASE WHEN $36::text = '' THEN ` + sqlRelatedViewOpBaseAfter + `
		WHEN $48::boolean THEN (c.sort_text IS NULL AND c.sort_num IS NULL AND c.sort_bool IS NULL AND ` + sqlRelatedViewOpBaseAfter + `)
		ELSE (
			(c.sort_text IS NULL AND c.sort_num IS NULL AND c.sort_bool IS NULL)
			OR CASE WHEN $39::boolean THEN (
				CASE WHEN $38::text IN ('number', 'percentage') THEN c.sort_num < $50::numeric
				WHEN $38::text = 'boolean' THEN c.sort_bool < $51::boolean
				ELSE c.sort_text < ($49::text COLLATE "C") END
			) ELSE (
				CASE WHEN $38::text IN ('number', 'percentage') THEN c.sort_num > $50::numeric
				WHEN $38::text = 'boolean' THEN c.sort_bool > $51::boolean
				ELSE c.sort_text > ($49::text COLLATE "C") END
			) END
			OR ((
				CASE WHEN $38::text IN ('number', 'percentage') THEN c.sort_num = $50::numeric
				WHEN $38::text = 'boolean' THEN c.sort_bool = $51::boolean
				ELSE c.sort_text = ($49::text COLLATE "C") END
			) AND ` + sqlRelatedViewOpBaseAfter + `)
		) END
	)`

	sqlRelatedViewOpAnchorPredicate = `((NOT $40::boolean) OR (
		CASE WHEN $33::text = '' THEN ` + sqlRelatedViewOpSortAfter + `
		WHEN $44::boolean THEN (c.group_text IS NULL AND c.group_num IS NULL AND c.group_bool IS NULL AND ` + sqlRelatedViewOpSortAfter + `)
		ELSE (
			(c.group_text IS NULL AND c.group_num IS NULL AND c.group_bool IS NULL)
			OR (
				CASE WHEN $35::text IN ('number', 'percentage') THEN c.group_num > $46::numeric
				WHEN $35::text = 'boolean' THEN c.group_bool > $47::boolean
				ELSE c.group_text > ($45::text COLLATE "C") END
			)
			OR ((
				CASE WHEN $35::text IN ('number', 'percentage') THEN c.group_num = $46::numeric
				WHEN $35::text = 'boolean' THEN c.group_bool = $47::boolean
				ELSE c.group_text = ($45::text COLLATE "C") END
			) AND ` + sqlRelatedViewOpSortAfter + `)
		) END
	))`

	sqlRelatedViewOpOrderBy = `group_text ASC NULLS LAST, group_num ASC NULLS LAST, group_bool ASC NULLS LAST,
		(CASE WHEN NOT $39::boolean THEN sort_text END) COLLATE "C" ASC NULLS LAST,
		(CASE WHEN $39::boolean THEN sort_text END) COLLATE "C" DESC NULLS LAST,
		CASE WHEN NOT $39::boolean THEN sort_num END ASC NULLS LAST,
		CASE WHEN $39::boolean THEN sort_num END DESC NULLS LAST,
		CASE WHEN NOT $39::boolean THEN sort_bool END ASC NULLS LAST,
		CASE WHEN $39::boolean THEN sort_bool END DESC NULLS LAST,
		created_at DESC, project_id COLLATE "C" DESC, id DESC`

	sqlRelatedViewOpSelect = `SELECT c.project_id, c.id, c.created_at, to_jsonb(c.source_ids),
		COALESCE(c.group_text, trim_scale(c.group_num)::text, c.group_bool::text),
		c.group_label,
		COALESCE(c.sort_text, trim_scale(c.sort_num)::text, c.sort_bool::text)
	FROM filtered_rows c`
)

func splitRelatedViewAnchorKey(kind string, value *string) (isNull bool, textVal, numVal, boolVal any) {
	if value == nil {
		return true, nil, nil, nil
	}
	switch kind {
	case "number", "percentage":
		return false, nil, *value, nil
	case "boolean":
		return false, nil, nil, *value
	default:
		return false, *value, nil, nil
	}
}

func discoverRelatedViewOperationColumnsStatic(ctx context.Context, anchor crossSpaceLinkReadAnchor, sources []detailRelatedSource,
	definitions []configmodel.ProjectRelatedViewColumn) ([]RecordRelatedViewColumn, error) {
	readable := make(map[string]bool)
	if len(sources) > 0 && slices.ContainsFunc(definitions, func(column configmodel.ProjectRelatedViewColumn) bool { return len(column.Mappings) != 0 }) {
		batch, err := buildRelatedViewSourceBatch(sources, nil, definitions, nil)
		if err != nil {
			return nil, err
		}
		// High cost estimates for authorization subplans can trigger expensive JIT compilation.
		// Limit this change to the request's read-only transaction. Settings writes also use discovery.
		if !anchor.access.writing {
			if _, err := anchor.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
				return nil, err
			}
		}
		args := batch.baseArgs(anchor)
		localRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
		localSelReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
		localSelReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
		localFilterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(5), authzsql.Param(6))

		localCandidates := `SELECT r.project_id, r.id, s.source_id
			FROM local_type_sources s
			JOIN records r ON r.tenant_id = $1 AND r.project_id = $3 AND r.type_id = s.type_id
			WHERE r.archived_at IS NULL AND ` + localRowVis + sqlRelatedViewWorkflowClause +
			` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
			` UNION ALL
			SELECT r.project_id, r.id, s.source_id
			FROM local_rel_sources s
			JOIN record_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.source_id = $4 AND l.relation_id = s.relation_id
			JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
			JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
			WHERE s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
			` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
				AND ` + localSelReadR + `))` + sqlRelatedViewWorkflowClause +
			` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
			` UNION ALL
			SELECT r.project_id, r.id, s.source_id
			FROM local_rel_sources s
			JOIN record_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.target_id = $4 AND l.relation_id = s.relation_id
			JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
			JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
			WHERE NOT s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
			` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
				AND ` + localSelReadAnchor + `))` + sqlRelatedViewWorkflowClause +
			` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))`

		crossPrefix := ` UNION ALL
			SELECT r.project_id, r.id, s.source_id
			FROM cross_sources s
			JOIN cross_space_record_links l ON l.tenant_id = $1 AND l.relation_id = s.relation_id
				AND ((l.source_project_id, l.source_record_id) = ($3, $4) OR (l.target_project_id, l.target_record_id) = ($3, $4))
			JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
			CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
			CROSS JOIN LATERAL (SELECT
				CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
				CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
				CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
			) endpoint
			JOIN accessible_projects project ON project.id = endpoint.project_id
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
			WHERE definition.state = 'active'
			AND (s.direction = '' OR opposite.outbound = (s.direction = 'outbound'))
			AND r.archived_at IS NULL
			AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
				OR $7 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
			AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
				OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))`

		// With fresh tenant data, PostgreSQL can inline the source scans inside
		// each column probe's nested loops. Share just the authorized keys across
		// probes. Field readability still applies per column, before pagination.
		candidateLinksPrefix := `, candidate_links AS MATERIALIZED (` + localCandidates + crossPrefix
		discoverSelectPrefix := `)
			SELECT wanted.column_id FROM (SELECT DISTINCT column_id FROM column_mappings) wanted
			CROSS JOIN LATERAL (SELECT 1
				FROM candidate_links linked
				JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, linked.project_id, linked.id)
				JOIN accessible_projects project ON project.id = linked.project_id
				JOIN column_mappings mapping ON (mapping.source_id, mapping.column_id) = (linked.source_id, wanted.column_id)` + relatedViewMappingJoin + `
				WHERE `

		var (
			rows *sql.Rows
			qErr error
		)
		if anchor.access.actor.IsApplication() {
			csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted)
			csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
			discRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
			rows, qErr = anchor.access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
				candidateLinksPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
				` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
				discoverSelectPrefix+discRead+` LIMIT 1) available`, args...)
		} else {
			csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted)
			csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(2), authzsql.Ref("project.admin"))
			discRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("project.admin"))
			rows, qErr = anchor.access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
				candidateLinksPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
				` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
				discoverSelectPrefix+discRead+` LIMIT 1) available`, args...)
		}
		ids, err := scanRows(rows, qErr, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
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

func queryRecordRelatedViewOperationsStatic(ctx context.Context, anchor crossSpaceLinkReadAnchor, sources []detailRelatedSource,
	definitions []configmodel.ProjectRelatedViewColumn, available []RecordRelatedViewColumn, operations RecordRelatedViewOperations,
	position relatedViewOperationCursor, limit int) ([]detailRelatedRow, error) {
	columns, err := recordRelatedViewOperationsColumns(operations, available)
	if err != nil {
		if position.RecordID != "" {
			return nil, conflict("stale_query_cursor", "关联视图的可查询列已更改，请重新加载")
		}
		return nil, err
	}
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	mappedFilterJSON, err := compileMappedFilterNodes(operations.Filter, byID)
	if err != nil {
		return nil, err
	}
	batch, err := buildRelatedViewSourceBatch(sources, nil, definitions, operations.Bindings)
	if err != nil {
		return nil, err
	}
	group, sort := byID[operations.GroupColumnID], byID[operations.SortColumnID]
	sortDesc := operations.SortDirection == "desc"

	localRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	localSelReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
	localSelReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
	localFilterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(5), authzsql.Param(6))

	localCandidates := `SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_type_sources s
		JOIN records r ON r.tenant_id = $1 AND r.project_id = $3 AND r.type_id = s.type_id
		WHERE r.archived_at IS NULL AND ` + localRowVis + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_rel_sources s
		JOIN record_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.source_id = $4 AND l.relation_id = s.relation_id
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
		` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
			AND ` + localSelReadR + `))` + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_rel_sources s
		JOIN record_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.target_id = $4 AND l.relation_id = s.relation_id
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE NOT s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
		` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
			AND ` + localSelReadAnchor + `))` + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))`

	crossPrefix := ` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM cross_sources s
		JOIN cross_space_record_links l ON l.tenant_id = $1 AND l.relation_id = s.relation_id
			AND ((l.source_project_id, l.source_record_id) = ($3, $4) OR (l.target_project_id, l.target_record_id) = ($3, $4))
		JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
		CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
		CROSS JOIN LATERAL (SELECT
			CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
			CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
			CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
		) endpoint
		JOIN accessible_projects project ON project.id = endpoint.project_id
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
		WHERE definition.state = 'active'
		AND (s.direction = '' OR opposite.outbound = (s.direction = 'outbound'))
		AND r.archived_at IS NULL
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
			OR $7 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
			OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))`

	mappedHead := `)` + sqlRelatedViewLinkedCTE + `, filtered_rows AS (
		SELECT linked.project_id, linked.id, linked.created_at, linked.source_ids,
			op_keys.group_text, op_keys.group_num, op_keys.group_bool, op_keys.group_label,
			op_keys.sort_text, op_keys.sort_num, op_keys.sort_bool
		FROM linked
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, linked.project_id, linked.id)
		JOIN accessible_projects project ON project.id = linked.project_id
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) = (r.tenant_id, r.project_id, r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT field.tenant_id, field.project_id, field.type_id, field.id, r.attributes->field.id AS raw
			FROM column_mappings mapping ` + relatedViewMappingJoin + `
			WHERE $34::boolean AND mapping.column_id = $33::text AND mapping.source_id = ANY(linked.source_ids) AND (`

	mappedMid := `)
			ORDER BY array_position(linked.source_ids, mapping.source_id) LIMIT 1
		) gf ON true
		LEFT JOIN LATERAL (
			SELECT field.tenant_id, field.project_id, field.type_id, field.id, r.attributes->field.id AS raw
			FROM column_mappings mapping ` + relatedViewMappingJoin + `
			WHERE $37::boolean AND mapping.column_id = $36::text AND mapping.source_id = ANY(linked.source_ids) AND (`

	mappedTail := `)
			ORDER BY array_position(linked.source_ids, mapping.source_id) LIMIT 1
		) sf ON true
		` + sqlRelatedViewOpMappedKeysLateral + `
		WHERE ($32::jsonb IS NULL OR (` + sqlMappedFilterInlinePrefix + `$32::jsonb` + sqlMappedFilterInlineMid1

	opBaseArgs := append(batch.baseArgs(anchor),
		mappedFilterJSON,
		group.id, group.mapped, group.kind,
		sort.id, sort.mapped, sort.kind, sortDesc,
	)

	isApp := anchor.access.actor.IsApplication()
	var anchorRow detailRelatedRow
	hasAnchor := position.RecordID != ""
	if hasAnchor {
		lookupArgs := append(slices.Clone(opBaseArgs), position.ProjectID, position.RecordID)
		var row detailRelatedRow
		if isApp {
			csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted)
			csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
			fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
			row, err = scanRelatedViewOperationRow(anchor.access.tx.QueryRowContext(ctx,
				`WITH `+sqlCrossSpaceAppProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
					`, candidate_links AS (`+localCandidates+crossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
					` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
					mappedHead+fieldRead+mappedMid+fieldRead+mappedTail+fieldRead+sqlMappedFilterInlineSuffix+`))) `+
					sqlRelatedViewOpSelect+` WHERE c.project_id = $40 AND c.id = $41 AND $39::boolean IS NOT NULL`, lookupArgs...))
		} else {
			csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted)
			csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(2), authzsql.Ref("project.admin"))
			fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("project.admin"))
			row, err = scanRelatedViewOperationRow(anchor.access.tx.QueryRowContext(ctx,
				`WITH `+sqlCrossSpaceMemberProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
					`, candidate_links AS (`+localCandidates+crossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
					` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
					mappedHead+fieldRead+mappedMid+fieldRead+mappedTail+fieldRead+sqlMappedFilterInlineSuffix+`))) `+
					sqlRelatedViewOpSelect+` WHERE c.project_id = $40 AND c.id = $41 AND $39::boolean IS NOT NULL`, lookupArgs...))
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && relatedViewOperationDigest(row) != position.Digest) {
			return nil, conflict("stale_query_cursor", "关联视图分页位置已更改，请重新加载")
		}
		if err != nil {
			return nil, err
		}
		anchorRow = row
	}

	var anchorAt, anchorID any
	anchorProject := ""
	var gNull, sNull bool
	var gText, gNum, gBool, sText, sNum, sBool any
	if hasAnchor {
		anchorAt, anchorProject, anchorID = anchorRow.at, anchorRow.ProjectID, anchorRow.RecordID
		gNull, gText, gNum, gBool = splitRelatedViewAnchorKey(group.kind, anchorRow.groupKey)
		sNull, sText, sNum, sBool = splitRelatedViewAnchorKey(sort.kind, anchorRow.sortKey)
	}
	pageArgs := append(opBaseArgs,
		hasAnchor, anchorAt, anchorProject, anchorID,
		gNull, gText, gNum, gBool,
		sNull, sText, sNum, sBool,
		limit,
	)

	var (
		rows *sql.Rows
		qErr error
	)
	if isApp {
		csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted)
		csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
		fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
		rows, qErr = anchor.access.tx.QueryContext(ctx,
			`WITH `+sqlCrossSpaceAppProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
				`, candidate_links AS (`+localCandidates+crossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
				` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
				mappedHead+fieldRead+mappedMid+fieldRead+mappedTail+fieldRead+sqlMappedFilterInlineSuffix+`))) `+
				sqlRelatedViewOpSelect+` WHERE `+sqlRelatedViewOpAnchorPredicate+` ORDER BY `+sqlRelatedViewOpOrderBy+` LIMIT $52`, pageArgs...)
	} else {
		csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted)
		csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(2), authzsql.Ref("project.admin"))
		fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("project.admin"))
		rows, qErr = anchor.access.tx.QueryContext(ctx,
			`WITH `+sqlCrossSpaceMemberProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
				`, candidate_links AS (`+localCandidates+crossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
				` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
				mappedHead+fieldRead+mappedMid+fieldRead+mappedTail+fieldRead+sqlMappedFilterInlineSuffix+`))) `+
				sqlRelatedViewOpSelect+` WHERE `+sqlRelatedViewOpAnchorPredicate+` ORDER BY `+sqlRelatedViewOpOrderBy+` LIMIT $52`, pageArgs...)
	}
	return scanRows(rows, qErr, scanRelatedViewOperationRow)
}

func countMatchedRelatedViewTargetsStatic(ctx context.Context, anchor crossSpaceLinkReadAnchor, sources []detailRelatedSource,
	targets []workitembiz.RelatedViewAttachTarget, definitions []configmodel.ProjectRelatedViewColumn, operations RecordRelatedViewOperations) (int, error) {
	filter := operations.Filter
	columns, err := recordRelatedViewOperationsColumns(RecordRelatedViewOperations{Filter: filter}, configuredRelatedViewColumns(definitions))
	if err != nil {
		return 0, err
	}
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	mappedFilterJSON, err := compileMappedFilterNodes(filter, byID)
	if err != nil {
		return 0, err
	}
	batch, err := buildRelatedViewSourceBatch(sources, targets, definitions, operations.Bindings)
	if err != nil {
		return 0, err
	}
	args := append(batch.baseArgs(anchor), mappedFilterJSON)

	localRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	localSelReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
	localSelReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
	localFilterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(5), authzsql.Param(6))

	localCandidates := `SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_type_sources s
		JOIN records r ON r.tenant_id = $1 AND r.project_id = $3 AND r.type_id = s.type_id
		WHERE r.archived_at IS NULL AND ` + localRowVis + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		sqlRelatedViewTargetScopeClause +
		` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_rel_sources s
		JOIN record_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.source_id = $4 AND l.relation_id = s.relation_id
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
		` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
			AND ` + localSelReadR + `))` + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		sqlRelatedViewTargetScopeClause +
		` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_rel_sources s
		JOIN record_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.target_id = $4 AND l.relation_id = s.relation_id
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE NOT s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
		` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
			AND ` + localSelReadAnchor + `))` + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		sqlRelatedViewTargetScopeClause

	crossPrefix := ` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM cross_sources s
		JOIN cross_space_record_links l ON l.tenant_id = $1 AND l.relation_id = s.relation_id
			AND ((l.source_project_id, l.source_record_id) = ($3, $4) OR (l.target_project_id, l.target_record_id) = ($3, $4))
		JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
		CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
		CROSS JOIN LATERAL (SELECT
			CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
			CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
			CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
		) endpoint
		JOIN accessible_projects project ON project.id = endpoint.project_id
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
		WHERE definition.state = 'active'
		AND (s.direction = '' OR opposite.outbound = (s.direction = 'outbound'))
		AND r.archived_at IS NULL
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
			OR $7 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
			OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))`

	matchTailPrefix := `)` + sqlRelatedViewLinkedCTE + `
		SELECT count(*) FROM linked
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, linked.project_id, linked.id)
		JOIN accessible_projects project ON project.id = linked.project_id
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) = (r.tenant_id, r.project_id, r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE (` + sqlMappedFilterInlinePrefix + `$32::jsonb` + sqlMappedFilterInlineMid1

	var matches int
	if anchor.access.actor.IsApplication() {
		csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted)
		csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
		fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
		err = anchor.access.tx.QueryRowContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
			`, candidate_links AS (`+localCandidates+crossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
			` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
			sqlRelatedViewTargetScopeClause+matchTailPrefix+fieldRead+sqlMappedFilterInlineSuffix+`)`, args...).Scan(&matches)
	} else {
		csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted)
		csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(2), authzsql.Ref("project.admin"))
		fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("project.admin"))
		err = anchor.access.tx.QueryRowContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+sqlRelatedViewCommonSourcesCTEs+
			`, candidate_links AS (`+localCandidates+crossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
			` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
			sqlRelatedViewTargetScopeClause+matchTailPrefix+fieldRead+sqlMappedFilterInlineSuffix+`)`, args...).Scan(&matches)
	}
	return matches, err
}

func matchProspectiveRelatedViewCandidatesStatic(ctx context.Context, anchor crossSpaceLinkReadAnchor, sources []detailRelatedSource,
	prospectiveSource detailRelatedSource, definitions []configmodel.ProjectRelatedViewColumn, operations RecordRelatedViewOperations,
	items []relatedViewProspectiveCandidate) ([]workitembiz.RelatedViewAttachTarget, error) {
	filter := operations.Filter
	columns, err := recordRelatedViewOperationsColumns(RecordRelatedViewOperations{Filter: filter}, configuredRelatedViewColumns(definitions))
	if err != nil {
		return nil, err
	}
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	mappedFilterJSON, err := compileMappedFilterNodes(filter, byID)
	if err != nil {
		return nil, err
	}
	batch, err := buildRelatedViewSourceBatch(sources, nil, definitions, operations.Bindings)
	if err != nil {
		return nil, err
	}
	candProjects := make([]string, len(items))
	candRecords := make([]string, len(items))
	candPatches := make([]string, len(items))
	for i, item := range items {
		candProjects[i], candRecords[i], candPatches[i] = item.target.ProjectID, item.target.RecordID, string(item.patch)
	}
	prospIsCross := prospectiveSource.cross != nil
	var prospRelID string
	var prospOutbound bool
	if prospIsCross {
		prospRelID = prospectiveSource.cross.selection.relationID
		prospOutbound = prospectiveSource.cross.selection.direction != recordLinkInbound
	} else {
		prospRelID = prospectiveSource.local.source.RelationID
		prospOutbound = prospectiveSource.local.source.Direction != recordLinkInbound
	}
	args := append(batch.baseArgs(anchor),
		mappedFilterJSON, candProjects, candRecords, candPatches,
		anchor.TypeID, prospIsCross, prospRelID, prospOutbound,
	)

	localRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	localSelReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
	localSelReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(5), authzsql.Param(6))
	localFilterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(5), authzsql.Param(6))

	prospLocalCandidates := `SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_type_sources s
		JOIN prospective_records r ON r.tenant_id = $1 AND r.project_id = $3 AND r.type_id = s.type_id
		WHERE r.archived_at IS NULL AND ` + localRowVis + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_rel_sources s
		JOIN prospective_local_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.source_id = $4 AND l.relation_id = s.relation_id
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN prospective_records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
		` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
			AND ` + localSelReadR + `))` + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))` +
		` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM local_rel_sources s
		JOIN prospective_local_links l ON l.tenant_id = $1 AND l.project_id = $3 AND l.target_id = $4 AND l.relation_id = s.relation_id
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN prospective_records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE NOT s.outbound AND anchor.archived_at IS NULL AND r.archived_at IS NULL AND ` + localRowVis +
		` AND (definition.target_field_id IS NULL OR $6::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) = (anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
			AND ` + localSelReadAnchor + `))` + sqlRelatedViewWorkflowClause +
		` AND (s.filter_nodes IS NULL OR (` + sqlLocalFilterInlinePrefix + `s.filter_nodes` + sqlLocalFilterInlineMid1 + localFilterRead + sqlLocalFilterInlineSuffix + `))`

	prospCrossPrefix := ` UNION ALL
		SELECT r.project_id, r.id, r.created_at, s.source_id, s.source_order
		FROM cross_sources s
		JOIN prospective_cross_links l ON l.tenant_id = $1 AND l.relation_id = s.relation_id
			AND ((l.source_project_id, l.source_record_id) = ($3, $4) OR (l.target_project_id, l.target_record_id) = ($3, $4))
		JOIN cross_space_relations definition ON (definition.tenant_id, definition.id) = (l.tenant_id, l.relation_id)
		CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AS outbound) opposite
		CROSS JOIN LATERAL (SELECT
			CASE WHEN opposite.outbound THEN l.target_project_id ELSE l.source_project_id END AS project_id,
			CASE WHEN opposite.outbound THEN l.target_type_id ELSE l.source_type_id END AS type_id,
			CASE WHEN opposite.outbound THEN l.target_record_id ELSE l.source_record_id END AS id
		) endpoint
		JOIN accessible_projects project ON project.id = endpoint.project_id
		JOIN prospective_records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, project.id, endpoint.type_id, endpoint.id)
		WHERE definition.state = 'active'
		AND (s.direction = '' OR opposite.outbound = (s.direction = 'outbound'))
		AND r.archived_at IS NULL
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END) = 0
			OR $7 = ANY(CASE WHEN opposite.outbound THEN definition.source_workflow_ids ELSE definition.target_workflow_ids END))
		AND (cardinality(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END) = 0
			OR r.flow_key = ANY(CASE WHEN opposite.outbound THEN definition.target_workflow_ids ELSE definition.source_workflow_ids END))`

	prospMatchTailPrefix := `)` + sqlRelatedViewLinkedCTE + `
		SELECT linked.project_id, linked.id FROM linked
		JOIN prospective_records r ON (r.tenant_id, r.project_id, r.id) = ($1, linked.project_id, linked.id)
		JOIN accessible_projects project ON project.id = linked.project_id
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision) = (r.tenant_id, r.project_id, r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
			(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE (` + sqlMappedFilterInlinePrefix + `$32::jsonb` + sqlMappedFilterInlineMid1

	var (
		rows *sql.Rows
		qErr error
	)
	if anchor.access.actor.IsApplication() {
		csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("project.admin"), authzsql.NotDeleted)
		csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
		fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''"), authzsql.Ref("project.admin"))
		rows, qErr = anchor.access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceAppProjectsCTE+sqlRelatedViewCommonSourcesCTEs+sqlRelatedViewProspectiveCTEs+
			`, candidate_links AS (`+prospLocalCandidates+prospCrossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
			` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
			prospMatchTailPrefix+fieldRead+sqlMappedFilterInlineSuffix+`)`, args...)
	} else {
		csRowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("project.admin"), authzsql.NotDeleted)
		csPortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(2), authzsql.Ref("project.admin"))
		fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("project.admin"))
		rows, qErr = anchor.access.tx.QueryContext(ctx, `WITH `+sqlCrossSpaceMemberProjectsCTE+sqlRelatedViewCommonSourcesCTEs+sqlRelatedViewProspectiveCTEs+
			`, candidate_links AS (`+prospLocalCandidates+prospCrossPrefix+` AND `+csRowVis+sqlRelatedViewWorkflowClause+
			` AND (s.portable_nodes IS NULL OR (`+sqlPortableFilterInlinePrefix+`s.portable_nodes`+sqlPortableFilterInlineMid1+csPortRead+sqlPortableFilterInlineSuffix+`))`+
			prospMatchTailPrefix+fieldRead+sqlMappedFilterInlineSuffix+`)`, args...)
	}
	return scanRows(rows, qErr, func(row scanner) (workitembiz.RelatedViewAttachTarget, error) {
		var key workitembiz.RelatedViewAttachTarget
		err := row.Scan(&key.ProjectID, &key.RecordID)
		return key, err
	})
}
