package crossspace

import (
	"encoding/json"
	"strconv"
	"strings"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

type relatedFieldPredicate struct {
	ID        string            `json:"id"`
	FieldID   string            `json:"field_id"`
	Labels    map[string]string `json:"labels,omitempty"`
	FieldKind string            `json:"field_kind"`
	Operator  string            `json:"operator"`
	JSONKind  string            `json:"json_kind"`
	Operand   string            `json:"operand"`
}

// encodeRelatedFieldPredicate binds the field comparison operands as data. The
// JSON path contains only numeric leaf IDs and Boolean operators selected by
// the normalized tree. PostgreSQL evaluates it over the leaf result object.
func encodeRelatedFieldPredicate(filter *crossspacemodel.CrossSpaceRelatedViewFilter,
	operand func(crossspacemodel.CrossSpaceRelatedViewFilter) (string, string, error),
) (any, any, error) {
	if filter == nil {
		return nil, nil, nil
	}
	var predicates []relatedFieldPredicate
	path, err := flattenRelatedFieldPredicate(*filter, operand, &predicates)
	if err != nil {
		return nil, nil, err
	}
	if predicates == nil {
		predicates = []relatedFieldPredicate{}
	}
	params, err := json.Marshal(predicates)
	return "$ ? (" + path + ")", string(params), err
}

func flattenRelatedFieldPredicate(filter crossspacemodel.CrossSpaceRelatedViewFilter,
	operand func(crossspacemodel.CrossSpaceRelatedViewFilter) (string, string, error),
	predicates *[]relatedFieldPredicate,
) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, op := filter.All, " && "
		if filter.Any != nil {
			children, op = filter.Any, " || "
		}
		paths := make([]string, 0, len(children))
		for _, child := range children {
			path, err := flattenRelatedFieldPredicate(child, operand, predicates)
			if err != nil {
				return "", err
			}
			paths = append(paths, path)
		}
		return "(" + strings.Join(paths, op) + ")", nil
	}
	if filter.AnchorFieldID != "" || filter.BoundFieldID == "" {
		return "1 == 0", nil
	}
	jsonKind, value, err := operand(filter)
	if err != nil {
		return "", err
	}
	id := strconv.Itoa(len(*predicates))
	*predicates = append(*predicates, relatedFieldPredicate{
		ID: id, FieldID: filter.BoundFieldID, Labels: filter.BoundLabels, FieldKind: filter.FieldKind, Operator: filter.Operator, JSONKind: jsonKind, Operand: value,
	})
	return `@."` + id + `" == true`, nil
}

// The three fragments form a static SELECT. The query provides the filter
// parameter record and the field policy predicate at the two seams.
const relatedFieldPredicateStart = `jsonb_path_exists(COALESCE((
	SELECT jsonb_object_agg(leaf.id, EXISTS (
		SELECT 1 FROM field_defs portable_field
		CROSS JOIN LATERAL (SELECT (r.attributes->portable_field.id) AS raw) stored
		CROSS JOIN LATERAL (SELECT
			CASE WHEN leaf.operator IN ('is_empty','is_set') THEN stored.raw
				WHEN leaf.field_kind = 'select' THEN (
					SELECT COALESCE(leaf.labels->portable_option.id,'""'::jsonb)
					FROM field_options portable_option
					WHERE (portable_option.tenant_id,portable_option.project_id,portable_option.type_id,portable_option.field_id) =
						(portable_field.tenant_id,portable_field.project_id,portable_field.type_id,portable_field.id)
					AND jsonb_typeof(stored.raw) = 'string'
					AND portable_option.id = (stored.raw #>> '{}'))
				WHEN leaf.field_kind = 'multi_select' AND jsonb_typeof(stored.raw) = 'array' THEN (
					SELECT CASE WHEN count(portable_option.id) = count(*)
						THEN COALESCE(jsonb_agg(COALESCE(leaf.labels->>portable_option.id,'') ORDER BY selected.ordinality), '[]'::jsonb) END
					FROM jsonb_array_elements(stored.raw) WITH ORDINALITY selected(value,ordinality)
					LEFT JOIN field_options portable_option
						ON (portable_option.tenant_id,portable_option.project_id,portable_option.type_id,portable_option.field_id) =
							(portable_field.tenant_id,portable_field.project_id,portable_field.type_id,portable_field.id)
						AND jsonb_typeof(selected.value) = 'string'
						AND portable_option.id = (selected.value #>> '{}'))
				WHEN leaf.field_kind <> 'multi_select' THEN stored.raw
			END AS raw
		) comparable
		CROSS JOIN LATERAL (SELECT CASE
			WHEN leaf.field_kind IN ('text','rich_text') THEN '""'::jsonb
			WHEN leaf.json_kind = 'array' THEN '[]'::jsonb END AS raw
		) empty
		WHERE (portable_field.tenant_id,portable_field.project_id,portable_field.type_id) = (r.tenant_id,r.project_id,r.type_id)
		AND portable_field.id = leaf.field_id AND portable_field.kind = leaf.field_kind
		AND `

const relatedFieldPredicateCompare = `
		AND CASE leaf.operator
			WHEN 'is_empty' THEN comparable.raw IS NULL OR comparable.raw = 'null'::jsonb OR comparable.raw = empty.raw
			WHEN 'is_set' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND (empty.raw IS NULL OR comparable.raw <> empty.raw)
			WHEN 'eq' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND comparable.raw = leaf.operand::jsonb
			WHEN 'ne' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND (empty.raw IS NULL OR comparable.raw <> empty.raw)
				AND comparable.raw <> leaf.operand::jsonb
			WHEN 'contains' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND CASE
				WHEN leaf.json_kind = 'array' THEN comparable.raw ? leaf.operand
				ELSE strpos(lower(r.attributes->>portable_field.id), lower(leaf.operand)) > 0 END
			WHEN 'lt' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND CASE
				WHEN leaf.field_kind = 'date' THEN (r.attributes->>portable_field.id) COLLATE "C" < (leaf.operand COLLATE "C")
				ELSE comparable.raw < leaf.operand::jsonb END
			WHEN 'lte' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND CASE
				WHEN leaf.field_kind = 'date' THEN (r.attributes->>portable_field.id) COLLATE "C" <= (leaf.operand COLLATE "C")
				ELSE comparable.raw <= leaf.operand::jsonb END
			WHEN 'gt' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND CASE
				WHEN leaf.field_kind = 'date' THEN (r.attributes->>portable_field.id) COLLATE "C" > (leaf.operand COLLATE "C")
				ELSE comparable.raw > leaf.operand::jsonb END
			WHEN 'gte' THEN jsonb_typeof(comparable.raw) = leaf.json_kind AND CASE
				WHEN leaf.field_kind = 'date' THEN (r.attributes->>portable_field.id) COLLATE "C" >= (leaf.operand COLLATE "C")
				ELSE comparable.raw >= leaf.operand::jsonb END
			ELSE false
		END
	))
	FROM jsonb_to_recordset(filter_params.predicates) leaf(id text, field_id text, labels jsonb, field_kind text, operator text, json_kind text, operand text)
), '{}'::jsonb), filter_params.path)`
