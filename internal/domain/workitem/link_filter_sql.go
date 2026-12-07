package workitem

import (
	"encoding/json"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
)

type compiledLocalFilterNode struct {
	Idx       int             `json:"idx"`
	Parent    int             `json:"parent"`
	Depth     int             `json:"depth"`
	Op        string          `json:"op"`
	FieldID   string          `json:"fieldId,omitempty"`
	FieldKind string          `json:"fieldKind,omitempty"`
	JSONKind  string          `json:"jsonKind,omitempty"`
	Operator  string          `json:"operator,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	ValueText string          `json:"valueText,omitempty"`
}

func compileLocalFilterNodes(filter *RecordQueryFilter, fields map[string]configmodel.Field) (any, error) {
	if filter == nil {
		return nil, nil
	}
	resolved := make(map[string]recordFilterField)
	for _, id := range collectRecordFilterFields(*filter, nil) {
		field := fields[id]
		resolved[id] = relatedViewFilterField(field.Kind, field.Options)
	}
	var nodes []compiledLocalFilterNode
	var walk func(node RecordQueryFilter, parent, depth int) error
	walk = func(node RecordQueryFilter, parent, depth int) error {
		idx := len(nodes)
		if node.All != nil || node.Any != nil {
			op := "all"
			children := node.All
			if node.Any != nil {
				op = "any"
				children = node.Any
			}
			nodes = append(nodes, compiledLocalFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := walk(child, idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		field, ok := resolved[node.FieldID]
		if !ok {
			return invalidRecordFilter("字段不属于当前工作项类型")
		}
		if node.AnchorFieldID != "" {
			nodes = append(nodes, compiledLocalFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: "false"})
			return nil
		}
		jsonKind, value, err := recordFilterOperand(node, field)
		if err != nil {
			return err
		}
		leaf := compiledLocalFilterNode{
			Idx: idx, Parent: parent, Depth: depth, Op: "leaf",
			FieldID: node.FieldID, FieldKind: field.kind, JSONKind: jsonKind, Operator: node.Operator,
		}
		if node.Operator != "is_empty" && node.Operator != "is_set" {
			if node.Operator == "contains" || (field.kind == "date" && (node.Operator == "lt" || node.Operator == "lte" || node.Operator == "gt" || node.Operator == "gte")) {
				leaf.ValueText = value
			} else {
				leaf.Value = json.RawMessage(value)
			}
		}
		nodes = append(nodes, leaf)
		return nil
	}
	if err := walk(*filter, -1, 1); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

type compiledPortableFilterNode struct {
	Idx       int             `json:"idx"`
	Parent    int             `json:"parent"`
	Depth     int             `json:"depth"`
	Op        string          `json:"op"`
	FieldKey  string          `json:"fieldKey,omitempty"`
	FieldKind string          `json:"fieldKind,omitempty"`
	JSONKind  string          `json:"jsonKind,omitempty"`
	Operator  string          `json:"operator,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	ValueText string          `json:"valueText,omitempty"`
}

func compilePortableFilterNodes(filter *crossspacekit.CrossSpaceRelatedViewFilter) (any, error) {
	if filter == nil {
		return nil, nil
	}
	var nodes []compiledPortableFilterNode
	var walk func(node crossspacekit.CrossSpaceRelatedViewFilter, parent, depth int) error
	walk = func(node crossspacekit.CrossSpaceRelatedViewFilter, parent, depth int) error {
		idx := len(nodes)
		if node.All != nil || node.Any != nil {
			op := "all"
			children := node.All
			if node.Any != nil {
				op = "any"
				children = node.Any
			}
			nodes = append(nodes, compiledPortableFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := walk(child, idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if node.AnchorFieldID != "" {
			nodes = append(nodes, compiledPortableFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: "false"})
			return nil
		}
		jsonKind, operand, err := crossSpaceRelatedFilterOperand(node)
		if err != nil {
			return err
		}
		leaf := compiledPortableFilterNode{
			Idx: idx, Parent: parent, Depth: depth, Op: "leaf",
			FieldKey: node.FieldKey, FieldKind: node.FieldKind, JSONKind: jsonKind, Operator: node.Operator,
		}
		if node.Operator != "is_empty" && node.Operator != "is_set" {
			if node.Operator == "contains" || (node.FieldKind == "date" && (node.Operator == "lt" || node.Operator == "lte" || node.Operator == "gt" || node.Operator == "gte")) {
				leaf.ValueText = operand
			} else {
				leaf.Value = json.RawMessage(operand)
			}
		}
		nodes = append(nodes, leaf)
		return nil
	}
	if err := walk(*filter, -1, 1); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

type compiledMappedFilterNode struct {
	Idx       int             `json:"idx"`
	Parent    int             `json:"parent"`
	Depth     int             `json:"depth"`
	Op        string          `json:"op"`
	ColumnID  string          `json:"columnId,omitempty"`
	IsField   bool            `json:"isField,omitempty"`
	ColKind   string          `json:"colKind,omitempty"`
	JSONKind  string          `json:"jsonKind,omitempty"`
	Operator  string          `json:"operator,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	ValueText string          `json:"valueText,omitempty"`
}

func compileMappedFilterNodes(filter *RecordQueryFilter, columns map[string]relatedViewOperationColumn) (any, error) {
	if filter == nil {
		return nil, nil
	}
	var nodes []compiledMappedFilterNode
	var walk func(node RecordQueryFilter, parent, depth int) error
	walk = func(node RecordQueryFilter, parent, depth int) error {
		idx := len(nodes)
		if node.All != nil || node.Any != nil {
			op := "all"
			children := node.All
			if node.Any != nil {
				op = "any"
				children = node.Any
			}
			nodes = append(nodes, compiledMappedFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := walk(child, idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		column := columns[node.FieldID]
		jsonKind, operand, err := crossSpaceRelatedFilterOperand(crossspacekit.CrossSpaceRelatedViewFilter{
			FieldKind: column.kind, Operator: node.Operator, Value: node.Value,
		})
		if err != nil {
			return err
		}
		leaf := compiledMappedFilterNode{
			Idx: idx, Parent: parent, Depth: depth, Op: "leaf",
			ColumnID: column.id, IsField: column.mapped, ColKind: column.kind,
			JSONKind: jsonKind, Operator: node.Operator,
		}
		if node.Operator != "is_empty" && node.Operator != "is_set" {
			if node.Operator == "contains" || (column.kind == "date" && (node.Operator == "lt" || node.Operator == "lte" || node.Operator == "gt" || node.Operator == "gte")) {
				leaf.ValueText = operand
			} else {
				leaf.Value = json.RawMessage(operand)
			}
		}
		nodes = append(nodes, leaf)
		return nil
	}
	if err := walk(*filter, -1, 1); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

const (
	// Static accessible_projects CTEs matching crossSpaceAccessibleProjects.
	sqlCrossSpaceAppProjectsCTE = `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
		FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`

	sqlCrossSpaceMemberProjectsCTE = `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
		FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`

	// Static local filter AST evaluation fragments (depths 1..4).
	sqlLocalFilterNodesSelect = `SELECT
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

	sqlLocalFilterValueMatch = `COALESCE((CASE n.operator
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
		ELSE false END), false)`

	sqlLocalFilterRollupSuffix = `, d3 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM leaf c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM leaf c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM leaf l WHERE l.depth = 3
	), d2 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM d3 c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM d3 c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM leaf l WHERE l.depth = 2
	)
	SELECT COALESCE(
		CASE l.op
		WHEN 'all' THEN (SELECT bool_and(c.ok) FROM d2 c WHERE c.parent = l.idx)
		WHEN 'any' THEN (SELECT bool_or(c.ok) FROM d2 c WHERE c.parent = l.idx)
		ELSE l.ok END,
		false)
	FROM leaf l WHERE l.idx = 0`

	// Inline local filter evaluation prefix/mid/suffix (caller supplies jsonb expr and FieldReadable expr).
	sqlLocalFilterInlinePrefix = `WITH fnodes AS (` + sqlLocalFilterNodesSelect
	sqlLocalFilterInlineMid1   = `) AS el), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE(((` + sqlLocalFilterValueMatch + `) AND EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
					= (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (`
	sqlLocalFilterInlineSuffix = `))), false)
			ELSE NULL::boolean END AS ok
		FROM fnodes n
	)` + sqlLocalFilterRollupSuffix

	// Static portable (cross-space) filter AST evaluation fragments (depths 1..4).
	sqlPortableFilterInlinePrefix = `WITH pnodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			COALESCE(el->>'fieldKey', '') AS field_key,
			COALESCE(el->>'fieldKind', '') AS field_kind,
			COALESCE(el->>'jsonKind', '') AS json_kind,
			COALESCE(el->>'operator', '') AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text
		FROM jsonb_array_elements(`

	sqlPortableFilterInlineMid1 = `) AS el), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				EXISTS (
					SELECT 1 FROM field_defs portable_field
					WHERE (portable_field.tenant_id, portable_field.project_id, portable_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					  AND portable_field.key = n.field_key
					  AND portable_field.kind = n.field_kind
					  AND (`

	sqlPortableFilterInlineSuffix = `)
					  AND CASE
					  WHEN n.operator = 'is_empty' THEN
						(r.attributes->portable_field.id) IS NULL
						OR (r.attributes->portable_field.id) = 'null'::jsonb
						OR (n.field_kind IN ('text','rich_text') AND (r.attributes->portable_field.id) = '""'::jsonb)
						OR (n.json_kind = 'array' AND (r.attributes->portable_field.id) = '[]'::jsonb)
					  WHEN n.operator = 'is_set' THEN
						jsonb_typeof(r.attributes->portable_field.id) = n.json_kind
						AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->portable_field.id) <> '""'::jsonb)
						AND (n.json_kind <> 'array' OR (r.attributes->portable_field.id) <> '[]'::jsonb)
					  WHEN n.field_kind = 'select' THEN
						jsonb_typeof(r.attributes->portable_field.id) = 'string'
						AND EXISTS (
							SELECT 1 FROM field_options portable_option
							WHERE (portable_option.tenant_id, portable_option.project_id, portable_option.type_id, portable_option.field_id) =
								  (portable_field.tenant_id, portable_field.project_id, portable_field.type_id, portable_field.id)
							  AND portable_option.id = (r.attributes->>portable_field.id)
							  AND CASE n.operator
								WHEN 'eq' THEN to_jsonb(portable_option.label) = n.val
								WHEN 'ne' THEN to_jsonb(portable_option.label) <> n.val
								ELSE false END
						)
					  WHEN n.field_kind = 'multi_select' THEN
						jsonb_typeof(r.attributes->portable_field.id) = 'array'
						AND EXISTS (
							SELECT 1 FROM (
								SELECT CASE WHEN count(portable_option.id) = count(*) THEN
									COALESCE(jsonb_agg(portable_option.label ORDER BY selected.ordinality), '[]'::jsonb) END AS labels
								FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.attributes->portable_field.id) = 'array' THEN r.attributes->portable_field.id ELSE '[]'::jsonb END)
									WITH ORDINALITY selected(value, ordinality)
								LEFT JOIN field_options portable_option ON
									(portable_option.tenant_id, portable_option.project_id, portable_option.type_id, portable_option.field_id) =
									(portable_field.tenant_id, portable_field.project_id, portable_field.type_id, portable_field.id)
									AND jsonb_typeof(selected.value) = 'string' AND portable_option.id = (selected.value #>> '{}')
							) portable_selection
							WHERE CASE n.operator
								WHEN 'eq' THEN jsonb_typeof(portable_selection.labels) = 'array' AND portable_selection.labels = n.val
								WHEN 'ne' THEN jsonb_typeof(portable_selection.labels) = 'array' AND portable_selection.labels <> '[]'::jsonb AND portable_selection.labels <> n.val
								WHEN 'contains' THEN jsonb_typeof(portable_selection.labels) = 'array' AND (portable_selection.labels ? n.val_text)
								ELSE false END
						)
					  ELSE CASE n.operator
						WHEN 'eq' THEN
							jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND (r.attributes->portable_field.id) = n.val
						WHEN 'ne' THEN
							jsonb_typeof(r.attributes->portable_field.id) = n.json_kind
							AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->portable_field.id) <> '""'::jsonb)
							AND (n.json_kind <> 'array' OR (r.attributes->portable_field.id) <> '[]'::jsonb)
							AND (r.attributes->portable_field.id) <> n.val
						WHEN 'contains' THEN
							CASE WHEN n.json_kind = 'array' THEN
								jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND ((r.attributes->portable_field.id) ? n.val_text)
							ELSE
								jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND strpos(lower(r.attributes->>portable_field.id), lower(n.val_text)) > 0
							END
						WHEN 'lt' THEN
							jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
								THEN (r.attributes->>portable_field.id) COLLATE "C" < (n.val_text COLLATE "C")
								ELSE (r.attributes->portable_field.id) < n.val END
						WHEN 'lte' THEN
							jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
								THEN (r.attributes->>portable_field.id) COLLATE "C" <= (n.val_text COLLATE "C")
								ELSE (r.attributes->portable_field.id) <= n.val END
						WHEN 'gt' THEN
							jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
								THEN (r.attributes->>portable_field.id) COLLATE "C" > (n.val_text COLLATE "C")
								ELSE (r.attributes->portable_field.id) > n.val END
						WHEN 'gte' THEN
							jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
								THEN (r.attributes->>portable_field.id) COLLATE "C" >= (n.val_text COLLATE "C")
								ELSE (r.attributes->portable_field.id) >= n.val END
						ELSE false END
					  END
				)
			), false)
			ELSE NULL::boolean END AS ok
		FROM pnodes n
	)` + sqlLocalFilterRollupSuffix

	// Static mapped-column filter evaluation fragments (used by QueryRecordRelatedView,
	// requireRelatedViewWriteFilter, and relatedViewCandidateFilter.match).
	sqlMappedFilterInlinePrefix = `WITH mnodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			COALESCE(el->>'columnId', '') AS col_id,
			COALESCE((el->>'isField')::boolean, false) AS is_field,
			COALESCE(el->>'colKind', '') AS col_kind,
			COALESCE(el->>'jsonKind', '') AS json_kind,
			COALESCE(el->>'operator', '') AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text
		FROM jsonb_array_elements(`

	sqlMappedFilterInlineMid1 = `) AS el), resolved AS (
		SELECT n.idx, n.parent, n.depth, n.op, n.col_kind, n.json_kind, n.operator, n.val, n.val_text,
			CASE WHEN NOT n.is_field THEN true ELSE mf.id IS NOT NULL END AS readable,
			CASE WHEN NOT n.is_field THEN
				to_jsonb(CASE n.col_id
					WHEN 'title' THEN r.title
					WHEN 'status' THEN COALESCE(NULLIF(` + recordLinkStatusLabelSQL + `, ''), r.status)
					WHEN 'type' THEN kind.name
					ELSE project.name END)
			ELSE mf.raw END AS raw_val,
			CASE WHEN NOT n.is_field THEN
				to_jsonb(CASE n.col_id
					WHEN 'title' THEN r.title
					WHEN 'status' THEN COALESCE(NULLIF(` + recordLinkStatusLabelSQL + `, ''), r.status)
					WHEN 'type' THEN kind.name
					ELSE project.name END)
			WHEN n.col_kind = 'select' THEN
				(SELECT to_jsonb(po.label) FROM field_options po
				 WHERE (po.tenant_id, po.project_id, po.type_id, po.field_id) = (mf.tenant_id, mf.project_id, mf.type_id, mf.id)
				   AND jsonb_typeof(mf.raw) = 'string' AND po.id = (mf.raw #>> '{}'))
			WHEN n.col_kind = 'multi_select' THEN
				CASE WHEN jsonb_typeof(mf.raw) = 'array' THEN (
					SELECT CASE WHEN count(po.id) = count(*) THEN
						COALESCE(jsonb_agg(po.label ORDER BY sel.ordinality), '[]'::jsonb) END
					FROM jsonb_array_elements(mf.raw) WITH ORDINALITY sel(value, ordinality)
					LEFT JOIN field_options po ON
						(po.tenant_id, po.project_id, po.type_id, po.field_id) = (mf.tenant_id, mf.project_id, mf.type_id, mf.id)
						AND jsonb_typeof(sel.value) = 'string' AND po.id = (sel.value #>> '{}')
				) END
			ELSE mf.raw END AS cmp_val
		FROM mnodes n
		LEFT JOIN LATERAL (
			SELECT field.tenant_id, field.project_id, field.type_id, field.id, r.attributes->field.id AS raw
			FROM column_mappings mapping
			JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
				AND field.kind = mapping.field_kind
				AND ((mapping.field_id <> '' AND field.id = mapping.field_id) OR (mapping.field_key <> '' AND field.key = mapping.field_key))
			WHERE n.is_field
			  AND mapping.column_id = n.col_id
			  AND mapping.source_id = ANY(linked.source_ids)
			  AND (`

	sqlMappedFilterInlineSuffix = `)
			ORDER BY array_position(linked.source_ids, mapping.source_id) LIMIT 1
		) mf ON true
	), leaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((n.readable AND CASE n.operator
				WHEN 'is_empty' THEN
					n.raw_val IS NULL OR n.raw_val = 'null'::jsonb
					OR (n.col_kind IN ('text','rich_text') AND n.raw_val = '""'::jsonb)
					OR (n.json_kind = 'array' AND n.raw_val = '[]'::jsonb)
				WHEN 'is_set' THEN
					jsonb_typeof(n.raw_val) = n.json_kind
					AND (n.col_kind NOT IN ('text','rich_text') OR n.raw_val <> '""'::jsonb)
					AND (n.json_kind <> 'array' OR n.raw_val <> '[]'::jsonb)
				WHEN 'eq' THEN
					jsonb_typeof(n.cmp_val) = n.json_kind AND n.cmp_val = n.val
				WHEN 'ne' THEN
					jsonb_typeof(n.cmp_val) = n.json_kind
					AND (n.col_kind NOT IN ('text','rich_text') OR n.cmp_val <> '""'::jsonb)
					AND (n.json_kind <> 'array' OR n.cmp_val <> '[]'::jsonb)
					AND n.cmp_val <> n.val
				WHEN 'contains' THEN
					CASE WHEN n.json_kind = 'array' THEN
						jsonb_typeof(n.cmp_val) = n.json_kind AND (n.cmp_val ? n.val_text)
					ELSE
						jsonb_typeof(n.cmp_val) = n.json_kind AND strpos(lower(n.cmp_val #>> '{}'), lower(n.val_text)) > 0
					END
				WHEN 'lt' THEN
					jsonb_typeof(n.cmp_val) = n.json_kind AND CASE WHEN n.col_kind = 'date'
						THEN (n.cmp_val #>> '{}') COLLATE "C" < (n.val_text COLLATE "C")
						ELSE n.cmp_val < n.val END
				WHEN 'lte' THEN
					jsonb_typeof(n.cmp_val) = n.json_kind AND CASE WHEN n.col_kind = 'date'
						THEN (n.cmp_val #>> '{}') COLLATE "C" <= (n.val_text COLLATE "C")
						ELSE n.cmp_val <= n.val END
				WHEN 'gt' THEN
					jsonb_typeof(n.cmp_val) = n.json_kind AND CASE WHEN n.col_kind = 'date'
						THEN (n.cmp_val #>> '{}') COLLATE "C" > (n.val_text COLLATE "C")
						ELSE n.cmp_val > n.val END
				WHEN 'gte' THEN
					jsonb_typeof(n.cmp_val) = n.json_kind AND CASE WHEN n.col_kind = 'date'
						THEN (n.cmp_val #>> '{}') COLLATE "C" >= (n.val_text COLLATE "C")
						ELSE n.cmp_val >= n.val END
				ELSE false END), false)
			ELSE NULL::boolean END AS ok
		FROM resolved n
	)` + sqlLocalFilterRollupSuffix
)
