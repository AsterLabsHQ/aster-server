package panorama

import (
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
)

func invalidRecordFilter(message string) error {
	return errs.Invalid("invalid_record_filter", message)
}

func panoramaPublicFilterFields(filter panoramaquery.RecordQueryFilter, fields []fieldDef) map[string]configengine.RecordFilterField {
	names := configengine.CollectRecordFilterFields(filter, nil)
	filterFields := make(map[string]configengine.RecordFilterField, len(names))
	for _, field := range fields {
		if field.hasReadRestrictions() || !slices.Contains(names, field.ID) {
			continue
		}
		var options []string
		for _, option := range field.Options {
			options = append(options, option.ID)
		}
		filterFields[field.ID] = configengine.RecordFilterField{Kind: field.Kind, Options: options}
	}
	return filterFields
}

func validPanoramaFilter(filter *panoramaquery.RecordQueryFilter, fields []fieldDef) bool {
	if filter == nil {
		return true
	}
	_, err := compileSourceFilter(*filter, fields)
	return err == nil
}

func compileSourceFilter(filter panoramaquery.RecordQueryFilter, catalogFields []fieldDef) ([]configengine.CompiledRecordFilterNode, error) {
	return configengine.CompileRecordFilter(filter, panoramaPublicFilterFields(filter, catalogFields), configengine.RecordFilterNative)
}

func compileSourceFilterJSON(filter *panoramaquery.RecordQueryFilter, catalogFields []fieldDef) (any, error) {
	if filter == nil {
		return nil, nil
	}
	nodes, err := compileSourceFilter(*filter, catalogFields)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// Static SQL filter evaluation CTE fragments for table alias "r".
const (
	sqlFilterNodesCTEPrefix = `(WITH nodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			el->>'fieldId' AS field_id,
			el->>'fieldKind' AS field_kind,
			el->>'jsonKind' AS json_kind,
			el->>'operator' AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text
		FROM jsonb_array_elements(`

	sqlFilterLeafRPrefix = `) AS el
	), leaf AS MATERIALIZED (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				EXISTS (
					SELECT 1 FROM field_defs filter_field
					WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
						= (r.tenant_id, r.project_id, r.type_id, n.field_id)
					  AND (`

	sqlFilterLeafRBody = `)
				) AND CASE n.operator
				WHEN 'is_empty' THEN
					(r.attributes->n.field_id) IS NULL
					OR (r.attributes->n.field_id) = 'null'::jsonb
					OR (n.field_kind IN ('text','rich_text') AND (r.attributes->n.field_id) = '""'::jsonb)
					OR (n.json_kind = 'array' AND (r.attributes->n.field_id) = '[]'::jsonb)
				WHEN 'is_set' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind
					AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->n.field_id) <> '""'::jsonb)
					AND (n.json_kind <> 'array' OR (r.attributes->n.field_id) <> '[]'::jsonb)
				WHEN 'eq' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND (r.attributes->n.field_id) = n.val
				WHEN 'ne' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind
					AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->n.field_id) <> '""'::jsonb)
					AND (n.json_kind <> 'array' OR (r.attributes->n.field_id) <> '[]'::jsonb)
					AND (r.attributes->n.field_id) <> n.val
				WHEN 'contains' THEN
					CASE WHEN n.json_kind = 'array' THEN
						jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND ((r.attributes->n.field_id) ? n.val_text)
					ELSE
						jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND strpos(lower(r.attributes->>n.field_id), lower(n.val_text)) > 0
					END
				WHEN 'lt' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
						THEN (r.attributes->>n.field_id) COLLATE "C" < (n.val_text COLLATE "C")
						ELSE (r.attributes->n.field_id) < n.val END
				WHEN 'lte' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
						THEN (r.attributes->>n.field_id) COLLATE "C" <= (n.val_text COLLATE "C")
						ELSE (r.attributes->n.field_id) <= n.val END
				WHEN 'gt' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
						THEN (r.attributes->>n.field_id) COLLATE "C" > (n.val_text COLLATE "C")
						ELSE (r.attributes->n.field_id) > n.val END
				WHEN 'gte' THEN
					jsonb_typeof(r.attributes->n.field_id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
						THEN (r.attributes->>n.field_id) COLLATE "C" >= (n.val_text COLLATE "C")
						ELSE (r.attributes->n.field_id) >= n.val END
				ELSE false END
			), false)
			ELSE NULL::boolean END AS ok
		FROM nodes n
	)`

	sqlFilterNodesRollupSuffix = `, d3 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE(bool_and(c.ok), true)
			WHEN 'any' THEN COALESCE(bool_or(c.ok), false)
			ELSE bool_and(l.ok) END AS ok
		FROM leaf l
		LEFT JOIN leaf c ON c.parent = l.idx
		WHERE l.depth = 3
		GROUP BY l.idx, l.parent, l.depth, l.op
	), d2 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE(bool_and(c.ok), true)
			WHEN 'any' THEN COALESCE(bool_or(c.ok), false)
			ELSE bool_and(l.ok) END AS ok
		FROM leaf l
		LEFT JOIN d3 c ON c.parent = l.idx
		WHERE l.depth = 2
		GROUP BY l.idx, l.parent, l.depth, l.op
	)
	SELECT COALESCE(
		CASE l.op
		WHEN 'all' THEN COALESCE(bool_and(c.ok), true)
		WHEN 'any' THEN COALESCE(bool_or(c.ok), false)
		ELSE bool_and(l.ok) END,
		false)
	FROM leaf l
	LEFT JOIN d2 c ON c.parent = l.idx
	WHERE l.idx = 0
	GROUP BY l.idx, l.op)`
)
