package panorama

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func normalizePanoramaOperations(input ViewOperations) (ViewOperations, error) {
	filter, err := configengine.NormalizeBasicRecordQueryFilter(input.Filter)
	if err != nil {
		return ViewOperations{}, err
	}
	if (input.GroupColumnID != "" && !configIdentifier.MatchString(input.GroupColumnID)) ||
		(input.SortColumnID != "" && !configIdentifier.MatchString(input.SortColumnID)) {
		return ViewOperations{}, invalidPanoramaOperationColumn()
	}
	direction := input.SortDirection
	if input.SortColumnID != "" && direction == "" {
		direction = "asc"
	}
	if (input.SortColumnID == "" && direction != "") || (direction != "" && direction != "asc" && direction != "desc") {
		return ViewOperations{}, errs.Invalid("invalid_panorama_view_sort", "请选择有效的排序列和排序方向")
	}
	return ViewOperations{Filter: filter, SortColumnID: input.SortColumnID, SortDirection: direction, GroupColumnID: input.GroupColumnID}, nil
}

func invalidPanoramaOperationColumn() error {
	return errs.Invalid("invalid_panorama_view_column", "聚合列不存在或当前不支持筛选、排序和分组")
}

// Only current public fields may drive selection and ordering, regardless of
// whether the reader could see a restricted value in a particular record.
func panoramaOperationKinds(view storedPanoramaView, sources []panoramaQuerySource) map[string]string {
	active := make(map[[2]string]panoramaQuerySource, len(sources))
	for _, source := range sources {
		active[[2]string{source.source.ProjectID, source.source.TypeID}] = source
	}
	result := make(map[string]string, len(view.Columns))
	for _, column := range view.Columns {
		kind := view.ColumnKinds[column.ID]
		switch kind {
		case "text", "number", "percentage", "date", "boolean", "select":
		default:
			continue
		}
		mapped := false
		for _, mapping := range column.Mappings {
			source, visible := active[[2]string{mapping.ProjectID, mapping.TypeID}]
			if !visible {
				continue
			}
			if source.operationsDisallowed || !slices.ContainsFunc(source.mappings, func(entry panoramaQueryColumn) bool {
				return entry.id == column.ID && !entry.field.hasReadRestrictions()
			}) {
				mapped = false
				break
			}
			mapped = true
		}
		if mapped {
			result[column.ID] = kind
		}
	}
	return result
}

func panoramaOperationColumnIDs(operations ViewOperations) []string {
	var ids []string
	if operations.Filter != nil {
		ids = configengine.CollectRecordFilterFields(*operations.Filter, nil)
	}
	for _, id := range []string{operations.GroupColumnID, operations.SortColumnID} {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func operationColumnSQLKind(kind string) string {
	switch kind {
	case "number", "percentage":
		return "numeric"
	case "boolean":
		return "boolean"
	default:
		return "text"
	}
}

type compiledOpFilterNode struct {
	Idx      int    `json:"idx"`
	Parent   int    `json:"parent"`
	Depth    int    `json:"depth"`
	Op       string `json:"op"`
	ColumnID string `json:"columnId,omitempty"`
	ColKind  string `json:"colKind,omitempty"`
	SQLKind  string `json:"sqlKind,omitempty"`
	Operator string `json:"operator,omitempty"`
	ValText  string `json:"valText,omitempty"`
}

func compilePanoramaOperationFilter(filter panoramaquery.RecordQueryFilter, kinds map[string]string) ([]compiledOpFilterNode, error) {
	var nodes []compiledOpFilterNode
	var visit func(node panoramaquery.RecordQueryFilter, parent, depth int) error
	visit = func(node panoramaquery.RecordQueryFilter, parent, depth int) error {
		idx := len(nodes)
		if node.All != nil || node.Any != nil {
			op := "all"
			children := node.All
			if node.Any != nil {
				op = "any"
				children = node.Any
			}
			nodes = append(nodes, compiledOpFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := visit(child, idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		colKind := kinds[node.FieldID]
		if colKind == "" {
			return invalidPanoramaOperationColumn()
		}
		sqlKind := operationColumnSQLKind(colKind)
		if node.Operator == "is_empty" || node.Operator == "is_set" {
			nodes = append(nodes, compiledOpFilterNode{
				Idx: idx, Parent: parent, Depth: depth, Op: "leaf",
				ColumnID: node.FieldID, ColKind: colKind, SQLKind: sqlKind, Operator: node.Operator,
			})
			return nil
		}
		validateKind := colKind
		if validateKind == "select" {
			if node.Operator != "eq" && node.Operator != "ne" {
				return invalidRecordFilter("单选聚合列按选项名称比较，支持等于和不等于")
			}
			validateKind = "text"
		}
		_, valueRaw, valueText, err := configengine.CompileRecordFilterOperand(node, configengine.RecordFilterField{Kind: validateKind})
		if err != nil {
			return err
		}
		operandText := valueText
		if operandText == "" && len(valueRaw) != 0 {
			if sqlKind == "text" {
				if err := json.Unmarshal(valueRaw, &operandText); err != nil {
					return invalidRecordFilter("筛选比较值须为文本")
				}
			} else {
				operandText = string(valueRaw)
			}
		}
		nodes = append(nodes, compiledOpFilterNode{
			Idx: idx, Parent: parent, Depth: depth, Op: "leaf",
			ColumnID: node.FieldID, ColKind: colKind, SQLKind: sqlKind, Operator: node.Operator, ValText: operandText,
		})
		return nil
	}
	if err := visit(filter, -1, 1); err != nil {
		return nil, err
	}
	return nodes, nil
}

func validatePanoramaOperationColumns(operations ViewOperations, kinds map[string]string) ([]compiledOpFilterNode, error) {
	for _, id := range panoramaOperationColumnIDs(operations) {
		if kinds[id] == "" {
			return nil, invalidPanoramaOperationColumn()
		}
	}
	if operations.Filter != nil {
		return compilePanoramaOperationFilter(*operations.Filter, kinds)
	}
	return nil, nil
}

func validPanoramaDefaultOperations(operations ViewOperations, kinds map[string]string) bool {
	_, err := validatePanoramaOperationColumns(operations, kinds)
	return err == nil
}

type opSourceBatch struct {
	projectIDs    []string
	typeIDs       []string
	sourceIndexes []int
	unrestricted  []bool
	admins        []bool
	sourceFilters []any
	groupFieldIDs []string
	groupOptsJSON []any
	sortFieldIDs  []string
	sortOptsJSON  []any
	opColFields   []string
	opColOpts     []string
}

func buildOpSourceBatch(sources []panoramaQuerySource, operations ViewOperations, filterColumnIDs []string, filterProjectID string) (opSourceBatch, error) {
	var batch opSourceBatch
	for index, source := range sources {
		if filterProjectID != "" && source.source.ProjectID != filterProjectID {
			continue
		}
		srcFilter, err := compileSourceFilterJSON(source.source.Filter, source.catalogFields)
		if err != nil {
			return opSourceBatch{}, err
		}
		mappingByCol := indexBy(source.mappings, func(m panoramaQueryColumn) string { return m.id })

		groupFieldID, groupOpts, err := mappedColumnSpec(mappingByCol[operations.GroupColumnID].field)
		if err != nil {
			return opSourceBatch{}, err
		}
		sortFieldID, sortOpts, err := mappedColumnSpec(mappingByCol[operations.SortColumnID].field)
		if err != nil {
			return opSourceBatch{}, err
		}
		colFields := make(map[string]string, len(filterColumnIDs))
		colOpts := make(map[string]map[string][]string)
		for _, colID := range filterColumnIDs {
			field := mappingByCol[colID].field
			if field.ID == "" {
				continue
			}
			colFields[colID] = field.ID
			if field.Kind == "select" && len(field.Options) > 0 {
				optMap := make(map[string]string, len(field.Options))
				var parents map[string]string
				for _, opt := range field.Options {
					optMap[opt.ID] = opt.Label
					if opt.ParentID != "" {
						if parents == nil {
							parents = make(map[string]string)
						}
						parents[opt.ID] = opt.ParentID
					}
				}
				colOpts[colID] = FilterOptionLabelsWithParents(optMap, parents, operations.Bindings, source.source.ProjectID, source.source.TypeID, colID)
			}
		}
		colFieldsJSON, err := json.Marshal(colFields)
		if err != nil {
			return opSourceBatch{}, err
		}
		colOptsJSON, err := json.Marshal(colOpts)
		if err != nil {
			return opSourceBatch{}, err
		}
		batch.projectIDs = append(batch.projectIDs, source.source.ProjectID)
		batch.typeIDs = append(batch.typeIDs, source.source.TypeID)
		batch.sourceIndexes = append(batch.sourceIndexes, index)
		batch.unrestricted = append(batch.unrestricted, source.access.admin || source.typeUnrestricted)
		batch.admins = append(batch.admins, source.access.admin)
		batch.sourceFilters = append(batch.sourceFilters, srcFilter)
		batch.groupFieldIDs = append(batch.groupFieldIDs, groupFieldID)
		batch.groupOptsJSON = append(batch.groupOptsJSON, groupOpts)
		batch.sortFieldIDs = append(batch.sortFieldIDs, sortFieldID)
		batch.sortOptsJSON = append(batch.sortOptsJSON, sortOpts)
		batch.opColFields = append(batch.opColFields, string(colFieldsJSON))
		batch.opColOpts = append(batch.opColOpts, string(colOptsJSON))
	}
	return batch, nil
}

func mappedColumnSpec(field fieldDef) (string, any, error) {
	if field.ID == "" {
		return "", nil, nil
	}
	if field.Kind != "select" {
		return field.ID, nil, nil
	}
	if len(field.Options) == 0 {
		return "", nil, nil
	}
	optMap := make(map[string]string, len(field.Options))
	for _, option := range field.Options {
		optMap[option.ID] = option.Label
	}
	raw, err := json.Marshal(optMap)
	if err != nil {
		return "", nil, err
	}
	return field.ID, string(raw), nil
}

const (
	// Static SQL expression evaluating compiledOpFilterNode AST against record r + source mapping specs.
	sqlOpFilterEval = `(WITH nodes AS (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			el->>'columnId' AS col_id,
			el->>'colKind' AS col_kind,
			el->>'sqlKind' AS sql_kind,
			el->>'operator' AS operator,
			COALESCE(el->>'valText', '') AS val_text
		FROM jsonb_array_elements($17::jsonb) AS el
	), resolved AS (
		SELECT n.idx, n.parent, n.depth, n.op, n.col_kind, n.sql_kind, n.operator,
			CASE WHEN n.col_kind = 'select' THEN 'true' ELSE n.val_text END AS val_text,
			CASE WHEN fid IS NULL THEN NULL::text
			WHEN n.col_kind = 'select' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN ((src.op_col_opts->n.col_id)->NULLIF(r.attributes->>fid, '') ? n.val_text)::text END
			WHEN n.sql_kind = 'text' THEN
				CASE WHEN jsonb_typeof(r.attributes->fid) = 'string'
					THEN NULLIF(r.attributes->>fid, '') END
			END COLLATE "C" AS v_text,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'numeric' AND jsonb_typeof(r.attributes->fid) = 'number'
				THEN (r.attributes->>fid)::numeric END AS v_num,
			CASE WHEN fid IS NOT NULL AND n.sql_kind = 'boolean' AND jsonb_typeof(r.attributes->fid) = 'boolean'
				THEN (r.attributes->>fid)::boolean END AS v_bool
		FROM nodes n
		CROSS JOIN LATERAL (SELECT (src.op_col_fields->>n.col_id) AS fid) mapped_fid
	), leaf AS MATERIALIZED (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'leaf' THEN COALESCE(
				CASE n.operator
				WHEN 'is_empty' THEN (n.v_text IS NULL AND n.v_num IS NULL AND n.v_bool IS NULL)
				WHEN 'is_set' THEN (n.v_text IS NOT NULL OR n.v_num IS NOT NULL OR n.v_bool IS NOT NULL)
				WHEN 'contains' THEN strpos(lower(n.v_text COLLATE "default"), lower(n.val_text)) > 0
				WHEN 'eq' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text = (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num = n.val_text::numeric
					ELSE n.v_bool = n.val_text::boolean END
				WHEN 'ne' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text <> (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num <> n.val_text::numeric
					ELSE n.v_bool <> n.val_text::boolean END
				WHEN 'lt' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text < (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num < n.val_text::numeric
					ELSE n.v_bool < n.val_text::boolean END
				WHEN 'lte' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text <= (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num <= n.val_text::numeric
					ELSE n.v_bool <= n.val_text::boolean END
				WHEN 'gt' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text > (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num > n.val_text::numeric
					ELSE n.v_bool > n.val_text::boolean END
				WHEN 'gte' THEN CASE n.sql_kind
					WHEN 'text' THEN n.v_text >= (n.val_text COLLATE "C")
					WHEN 'numeric' THEN n.v_num >= n.val_text::numeric
					ELSE n.v_bool >= n.val_text::boolean END
				ELSE false END,
			false)
			ELSE NULL::boolean END AS ok
		FROM resolved n
	)` + sqlFilterNodesRollupSuffix

	sqlOpMappedKeysLateral = `CROSS JOIN LATERAL (
		SELECT
			CASE WHEN $18::text = '' OR src.group_field_id = '' THEN NULL::text
			WHEN $18::text = 'select' THEN
				CASE WHEN src.group_opts IS NOT NULL AND jsonb_typeof(r.attributes->src.group_field_id) = 'string'
					THEN (src.group_opts->>NULLIF(r.attributes->>src.group_field_id, '')) END
			WHEN $18::text IN ('text', 'date') THEN
				CASE WHEN jsonb_typeof(r.attributes->src.group_field_id) = 'string'
					THEN NULLIF(r.attributes->>src.group_field_id, '') END
			END COLLATE "C" AS group_text,
			CASE WHEN $18::text IN ('number', 'percentage') AND src.group_field_id <> '' AND jsonb_typeof(r.attributes->src.group_field_id) = 'number'
				THEN (r.attributes->>src.group_field_id)::numeric END AS group_num,
			CASE WHEN $18::text = 'boolean' AND src.group_field_id <> '' AND jsonb_typeof(r.attributes->src.group_field_id) = 'boolean'
				THEN (r.attributes->>src.group_field_id)::boolean END AS group_bool,
			CASE WHEN $19::text = '' OR src.sort_field_id = '' THEN NULL::text
			WHEN $19::text = 'select' THEN
				CASE WHEN src.sort_opts IS NOT NULL AND jsonb_typeof(r.attributes->src.sort_field_id) = 'string'
					THEN (src.sort_opts->>NULLIF(r.attributes->>src.sort_field_id, '')) END
			WHEN $19::text IN ('text', 'date') THEN
				CASE WHEN jsonb_typeof(r.attributes->src.sort_field_id) = 'string'
					THEN NULLIF(r.attributes->>src.sort_field_id, '') END
			END COLLATE "C" AS sort_text,
			CASE WHEN $19::text IN ('number', 'percentage') AND src.sort_field_id <> '' AND jsonb_typeof(r.attributes->src.sort_field_id) = 'number'
				THEN (r.attributes->>src.sort_field_id)::numeric END AS sort_num,
			CASE WHEN $19::text = 'boolean' AND src.sort_field_id <> '' AND jsonb_typeof(r.attributes->src.sort_field_id) = 'boolean'
				THEN (r.attributes->>src.sort_field_id)::boolean END AS sort_bool
	) mapped`

	sqlOpCandidatesCTESourceSpecs = `WITH source_specs AS MATERIALIZED (
		SELECT * FROM unnest(
			$3::text[], $4::text[], $5::integer[], $6::boolean[], $7::boolean[], $8::jsonb[],
			$9::text[], $10::jsonb[], $11::text[], $12::jsonb[], $13::jsonb[], $14::jsonb[]
		) AS s(
			project_id, type_id, source_index, unrestricted, admin, source_filter,
			group_field_id, group_opts, sort_field_id, sort_opts, op_col_fields, op_col_opts
		)
	)`

	sqlOpAnchorSortPredicatePrefix = `(
		CASE WHEN $19::text = '' THEN (`
	sqlOpAnchorSortPredicateMiddle = `)
		WHEN $27::boolean THEN (c.sort_text IS NULL AND c.sort_num IS NULL AND c.sort_bool IS NULL AND (`
	sqlOpAnchorSortPredicateSuffix = `))
		ELSE (
			(c.sort_text IS NULL AND c.sort_num IS NULL AND c.sort_bool IS NULL)
			OR CASE WHEN $20::boolean THEN (
				CASE WHEN $19::text IN ('number', 'percentage') THEN c.sort_num < $29::numeric
				WHEN $19::text = 'boolean' THEN c.sort_bool < $30::boolean
				ELSE c.sort_text < ($28::text COLLATE "C") END
			) ELSE (
				CASE WHEN $19::text IN ('number', 'percentage') THEN c.sort_num > $29::numeric
				WHEN $19::text = 'boolean' THEN c.sort_bool > $30::boolean
				ELSE c.sort_text > ($28::text COLLATE "C") END
			) END
			OR ((
				CASE WHEN $19::text IN ('number', 'percentage') THEN c.sort_num = $29::numeric
				WHEN $19::text = 'boolean' THEN c.sort_bool = $30::boolean
				ELSE c.sort_text = ($28::text COLLATE "C") END
			) AND (`
	sqlOpAnchorSortPredicateClose = `))
		) END
	)`

	sqlOpOuterSelect = `SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.title_key,
		COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(r.business_line_id, ''), r.source_index,
		COALESCE(r.group_text, trim_scale(r.group_num)::text, r.group_bool::text),
		COALESCE(r.sort_text, trim_scale(r.sort_num)::text, r.sort_bool::text)
	FROM selected r`

	sqlOpGroupSortOrderPrefix = `group_text ASC NULLS LAST, group_num ASC NULLS LAST, group_bool ASC NULLS LAST,
		CASE WHEN NOT $20::boolean THEN sort_text END ASC NULLS LAST,
		CASE WHEN $20::boolean THEN sort_text END DESC NULLS LAST,
		CASE WHEN NOT $20::boolean THEN sort_num END ASC NULLS LAST,
		CASE WHEN $20::boolean THEN sort_num END DESC NULLS LAST,
		CASE WHEN NOT $20::boolean THEN sort_bool END ASC NULLS LAST,
		CASE WHEN $20::boolean THEN sort_bool END DESC NULLS LAST, `

	sqlOpAnchorGroupPrefix = `((NOT $21::boolean) OR (
		CASE WHEN $18::text = '' THEN `
	sqlOpAnchorGroupMiddle1 = `
		WHEN $25::boolean THEN (c.group_text IS NULL AND c.group_num IS NULL AND c.group_bool IS NULL AND `
	sqlOpAnchorGroupMiddle2 = `)
		ELSE (
			(c.group_text IS NULL AND c.group_num IS NULL AND c.group_bool IS NULL)
			OR (
				CASE WHEN $18::text IN ('number', 'percentage') THEN c.group_num > $26::numeric
				WHEN $18::text = 'boolean' THEN c.group_bool > $31::boolean
				ELSE c.group_text > ($32::text COLLATE "C") END
			)
			OR ((
				CASE WHEN $18::text IN ('number', 'percentage') THEN c.group_num = $26::numeric
				WHEN $18::text = 'boolean' THEN c.group_bool = $31::boolean
				ELSE c.group_text = ($32::text COLLATE "C") END
			) AND `
	sqlOpAnchorGroupSuffix = `)
		) END
	))`

	sqlOpBaseAfterCreatedDesc = `(c.created_at < $22::timestamptz OR (c.created_at = $22::timestamptz AND (c.project_id COLLATE "C", c.id) < ($23::text COLLATE "C", $24::uuid)))`
	sqlOpBaseAfterCreatedAsc  = `(c.created_at > $22::timestamptz OR (c.created_at = $22::timestamptz AND (c.project_id COLLATE "C", c.id) > ($23::text COLLATE "C", $24::uuid)))`
	sqlOpBaseAfterTitleDesc   = `(c.title_key COLLATE "C" < ($22::text COLLATE "C") OR (c.title_key COLLATE "C" = ($22::text COLLATE "C") AND (c.project_id COLLATE "C", c.id) < ($23::text COLLATE "C", $24::uuid)))`
	sqlOpBaseAfterTitleAsc    = `(c.title_key COLLATE "C" > ($22::text COLLATE "C") OR (c.title_key COLLATE "C" = ($22::text COLLATE "C") AND (c.project_id COLLATE "C", c.id) > ($23::text COLLATE "C", $24::uuid)))`

	sqlOpOrderCreatedDesc = sqlOpGroupSortOrderPrefix + `created_at DESC, project_id COLLATE "C" DESC, id DESC`
	sqlOpOrderCreatedAsc  = sqlOpGroupSortOrderPrefix + `created_at ASC, project_id COLLATE "C" ASC, id ASC`
	sqlOpOrderTitleDesc   = sqlOpGroupSortOrderPrefix + `title_key COLLATE "C" DESC, project_id COLLATE "C" DESC, id DESC`
	sqlOpOrderTitleAsc    = sqlOpGroupSortOrderPrefix + `title_key COLLATE "C" ASC, project_id COLLATE "C" ASC, id ASC`

	sqlOpSortAfterCreatedDesc = sqlOpAnchorSortPredicatePrefix + sqlOpBaseAfterCreatedDesc + sqlOpAnchorSortPredicateMiddle + sqlOpBaseAfterCreatedDesc + sqlOpAnchorSortPredicateSuffix + sqlOpBaseAfterCreatedDesc + sqlOpAnchorSortPredicateClose
	sqlOpSortAfterCreatedAsc  = sqlOpAnchorSortPredicatePrefix + sqlOpBaseAfterCreatedAsc + sqlOpAnchorSortPredicateMiddle + sqlOpBaseAfterCreatedAsc + sqlOpAnchorSortPredicateSuffix + sqlOpBaseAfterCreatedAsc + sqlOpAnchorSortPredicateClose
	sqlOpSortAfterTitleDesc   = sqlOpAnchorSortPredicatePrefix + sqlOpBaseAfterTitleDesc + sqlOpAnchorSortPredicateMiddle + sqlOpBaseAfterTitleDesc + sqlOpAnchorSortPredicateSuffix + sqlOpBaseAfterTitleDesc + sqlOpAnchorSortPredicateClose
	sqlOpSortAfterTitleAsc    = sqlOpAnchorSortPredicatePrefix + sqlOpBaseAfterTitleAsc + sqlOpAnchorSortPredicateMiddle + sqlOpBaseAfterTitleAsc + sqlOpAnchorSortPredicateSuffix + sqlOpBaseAfterTitleAsc + sqlOpAnchorSortPredicateClose

	sqlOpAnchorCreatedDesc = sqlOpAnchorGroupPrefix + sqlOpSortAfterCreatedDesc + sqlOpAnchorGroupMiddle1 + sqlOpSortAfterCreatedDesc + sqlOpAnchorGroupMiddle2 + sqlOpSortAfterCreatedDesc + sqlOpAnchorGroupSuffix
	sqlOpAnchorCreatedAsc  = sqlOpAnchorGroupPrefix + sqlOpSortAfterCreatedAsc + sqlOpAnchorGroupMiddle1 + sqlOpSortAfterCreatedAsc + sqlOpAnchorGroupMiddle2 + sqlOpSortAfterCreatedAsc + sqlOpAnchorGroupSuffix
	sqlOpAnchorTitleDesc   = sqlOpAnchorGroupPrefix + sqlOpSortAfterTitleDesc + sqlOpAnchorGroupMiddle1 + sqlOpSortAfterTitleDesc + sqlOpAnchorGroupMiddle2 + sqlOpSortAfterTitleDesc + sqlOpAnchorGroupSuffix
	sqlOpAnchorTitleAsc    = sqlOpAnchorGroupPrefix + sqlOpSortAfterTitleAsc + sqlOpAnchorGroupMiddle1 + sqlOpSortAfterTitleAsc + sqlOpAnchorGroupMiddle2 + sqlOpSortAfterTitleAsc + sqlOpAnchorGroupSuffix

	sqlOpBodyCreated = sqlOpCandidatesCTESourceSpecs + `, candidates AS (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.business_line_id,
			''::text AS title_key, src.source_index,
			mapped.group_text, mapped.group_num, mapped.group_bool,
			mapped.sort_text, mapped.sort_num, mapped.sort_bool
		FROM source_specs src
		JOIN records r ON r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id
		` + sqlOpMappedKeysLateral + ` `
	sqlOpBodyTitle = sqlOpCandidatesCTESourceSpecs + `, candidates AS (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.business_line_id,
			(lower(r.title) COLLATE "C") AS title_key, src.source_index,
			mapped.group_text, mapped.group_num, mapped.group_bool,
			mapped.sort_text, mapped.sort_num, mapped.sort_bool
		FROM source_specs src
		JOIN records r ON r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id
		` + sqlOpMappedKeysLateral + ` `
	sqlOpTailCreatedDesc = ` ), selected AS MATERIALIZED (SELECT * FROM candidates c WHERE ` + sqlOpAnchorCreatedDesc + ` ORDER BY ` + sqlOpOrderCreatedDesc + ` LIMIT $33) ` + sqlOpOuterSelect + ` ORDER BY ` + sqlOpOrderCreatedDesc
	sqlOpTailCreatedAsc  = ` ), selected AS MATERIALIZED (SELECT * FROM candidates c WHERE ` + sqlOpAnchorCreatedAsc + ` ORDER BY ` + sqlOpOrderCreatedAsc + ` LIMIT $33) ` + sqlOpOuterSelect + ` ORDER BY ` + sqlOpOrderCreatedAsc
	sqlOpTailTitleDesc   = ` ), selected AS MATERIALIZED (SELECT * FROM candidates c WHERE ` + sqlOpAnchorTitleDesc + ` ORDER BY ` + sqlOpOrderTitleDesc + ` LIMIT $33) ` + sqlOpOuterSelect + ` ORDER BY ` + sqlOpOrderTitleDesc
	sqlOpTailTitleAsc    = ` ), selected AS MATERIALIZED (SELECT * FROM candidates c WHERE ` + sqlOpAnchorTitleAsc + ` ORDER BY ` + sqlOpOrderTitleAsc + ` LIMIT $33) ` + sqlOpOuterSelect + ` ORDER BY ` + sqlOpOrderTitleAsc
)

func queryPanoramaOperationCandidates(ctx context.Context, tx *sql.Tx, subject authz.Subject, sources []panoramaQuerySource,
	search string, limit int, order panoramaQueryOrder, operations ViewOperations, kinds map[string]string, position panoramaViewCursor,
) ([]panoramaQueryRow, error) {
	// Expression and operand validation is required even if no sources match.
	compiledFilter, err := validatePanoramaOperationColumns(operations, kinds)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, nil
	}
	var opFilterJSON any
	var filterColumnIDs []string
	if compiledFilter != nil {
		raw, err := json.Marshal(compiledFilter)
		if err != nil {
			return nil, err
		}
		opFilterJSON = string(raw)
		filterColumnIDs = configengine.CollectRecordFilterFields(*operations.Filter, nil)
	}
	fixedViewID := sources[0].fixedViewID
	groupKind := kinds[operations.GroupColumnID]
	sortKind := kinds[operations.SortColumnID]
	sortDesc := operations.SortDirection == "desc"

	var anchor panoramaQueryRow
	hasAnchor := position.ID != ""
	if hasAnchor {
		anchorBatch, err := buildOpSourceBatch(sources, operations, filterColumnIDs, position.ProjectID)
		if err != nil {
			return nil, err
		}
		anchor, err = lookupPanoramaOperationAnchor(ctx, tx, subject, anchorBatch, fixedViewID, search, opFilterJSON, groupKind, sortKind, order.title, position)
		if err != nil {
			return nil, err
		}
	}

	batch, err := buildOpSourceBatch(sources, operations, filterColumnIDs, "")
	if err != nil {
		return nil, err
	}

	hasSourceFilter := false
	allUnrestricted := true
	for i := range batch.sourceFilters {
		if batch.sourceFilters[i] != nil {
			hasSourceFilter = true
		}
		if !batch.unrestricted[i] {
			allUnrestricted = false
		}
	}
	hasOpFilter := opFilterJSON != nil

	var anchorPos, anchorProject, anchorID any
	var anchorGroupIsNull, anchorSortIsNull bool
	var anchorGroupText, anchorGroupNum, anchorGroupBool any
	var anchorSortText, anchorSortNum, anchorSortBool any
	if hasAnchor {
		if order.title {
			anchorPos = anchor.titleKey
		} else {
			anchorPos = anchor.item.CreatedAt
		}
		anchorProject = position.ProjectID
		anchorID = position.ID
		anchorGroupIsNull, anchorGroupText, anchorGroupNum, anchorGroupBool = splitAnchorTypedValue(groupKind, anchor.groupValue)
		anchorSortIsNull, anchorSortText, anchorSortNum, anchorSortBool = splitAnchorTypedValue(sortKind, anchor.sortValue)
	}

	args := []any{
		subject.TenantID(), subject.MemberID(),
		batch.projectIDs, batch.typeIDs, batch.sourceIndexes, batch.unrestricted, batch.admins, batch.sourceFilters,
		batch.groupFieldIDs, batch.groupOptsJSON, batch.sortFieldIDs, batch.sortOptsJSON, batch.opColFields, batch.opColOpts,
		fixedViewID, search, opFilterJSON, groupKind, sortKind, sortDesc,
		hasAnchor, anchorPos, anchorProject, anchorID,
		anchorGroupIsNull, anchorGroupNum, anchorSortIsNull, anchorSortText, anchorSortNum, anchorSortBool,
		anchorGroupBool, anchorGroupText, limit + 1,
	}

	// Fast path: no source filter, no op filter, no fixed view, and all sources unrestricted.
	// Omits RowVisible, panorama_view_records, and both filter CTE subplans so PG17 keeps
	// planner cost low and never triggers LLVM JIT compilation.
	if !hasSourceFilter && !hasOpFilter && allUnrestricted && fixedViewID == "" {
		return runOpCandidatesFast(ctx, tx, order, args)
	}
	if !hasSourceFilter && !hasOpFilter {
		return runOpCandidatesNoFilters(ctx, tx, order, args)
	}
	if !hasOpFilter {
		return runOpCandidatesSourceFilterOnly(ctx, tx, order, args)
	}
	if !hasSourceFilter {
		return runOpCandidatesOpFilterOnly(ctx, tx, order, args)
	}
	return runOpCandidatesFull(ctx, tx, order, args)
}

func runOpCandidatesFast(ctx context.Context, tx *sql.Tx, order panoramaQueryOrder, args []any) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	candidatesWhere := `WHERE ` + lifecycle + `
		AND ($16::text = '' OR strpos(lower(r.title), lower($16::text)) > 0)
		AND ($2::text IS NOT NULL AND $15::text IS NOT NULL AND ($17::jsonb IS NULL OR true))`
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedDesc, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedAsc, args...)
	case panoramaquery.RecordQueryTitleDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleDesc, args...)
	default:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleAsc, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanOperationPanoramaRow)
}

func runOpCandidatesNoFilters(ctx context.Context, tx *sql.Tx, order panoramaQueryOrder, args []any) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	candidatesWhere := `WHERE ` + lifecycle + `
		AND (src.unrestricted OR ` + rowVisible + `)
		AND ($15::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $15::text, r.project_id, r.id)))
		AND ($16::text = '' OR strpos(lower(r.title), lower($16::text)) > 0)
		AND ($17::jsonb IS NULL OR true)`
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedDesc, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedAsc, args...)
	case panoramaquery.RecordQueryTitleDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleDesc, args...)
	default:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleAsc, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanOperationPanoramaRow)
}

func runOpCandidatesSourceFilterOnly(ctx context.Context, tx *sql.Tx, order panoramaQueryOrder, args []any) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	candidatesWhere := `WHERE ` + lifecycle + `
		AND (src.unrestricted OR ` + rowVisible + `)
		AND ($15::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $15::text, r.project_id, r.id)))
		AND ($16::text = '' OR strpos(lower(r.title), lower($16::text)) > 0)
		AND (src.source_filter IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.source_filter` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
		AND ($17::jsonb IS NULL OR true)`
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedDesc, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedAsc, args...)
	case panoramaquery.RecordQueryTitleDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleDesc, args...)
	default:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleAsc, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanOperationPanoramaRow)
}

func runOpCandidatesOpFilterOnly(ctx context.Context, tx *sql.Tx, order panoramaQueryOrder, args []any) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	candidatesWhere := `WHERE ` + lifecycle + `
		AND (src.unrestricted OR ` + rowVisible + `)
		AND ($15::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $15::text, r.project_id, r.id)))
		AND ($16::text = '' OR strpos(lower(r.title), lower($16::text)) > 0)
		AND ($17::jsonb IS NULL OR ` + sqlOpFilterEval + `)`
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedDesc, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedAsc, args...)
	case panoramaquery.RecordQueryTitleDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleDesc, args...)
	default:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleAsc, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanOperationPanoramaRow)
}

func runOpCandidatesFull(ctx context.Context, tx *sql.Tx, order panoramaQueryOrder, args []any) ([]panoramaQueryRow, error) {
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))
	candidatesWhere := `WHERE ` + lifecycle + `
		AND (src.unrestricted OR ` + rowVisible + `)
		AND ($15::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
			WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $15::text, r.project_id, r.id)))
		AND ($16::text = '' OR strpos(lower(r.title), lower($16::text)) > 0)
		AND (src.source_filter IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.source_filter` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
		AND ($17::jsonb IS NULL OR ` + sqlOpFilterEval + `)`
	var rows *sql.Rows
	var err error
	switch order.sort {
	case panoramaquery.RecordQueryCreatedDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedDesc, args...)
	case panoramaquery.RecordQueryCreatedAsc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyCreated+candidatesWhere+sqlOpTailCreatedAsc, args...)
	case panoramaquery.RecordQueryTitleDesc:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleDesc, args...)
	default:
		rows, err = tx.QueryContext(ctx, sqlOpBodyTitle+candidatesWhere+sqlOpTailTitleAsc, args...)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanOperationPanoramaRow)
}

func splitAnchorTypedValue(kind string, value *string) (isNull bool, textVal, numVal, boolVal any) {
	if value == nil {
		return true, nil, nil, nil
	}
	switch operationColumnSQLKind(kind) {
	case "numeric":
		return false, nil, *value, nil
	case "boolean":
		return false, nil, nil, *value == "true"
	default:
		return false, *value, nil, nil
	}
}

func lookupPanoramaOperationAnchor(ctx context.Context, tx *sql.Tx, subject authz.Subject, batch opSourceBatch,
	fixedViewID, search string, opFilterJSON any, groupKind, sortKind string, useTitle bool, cursor panoramaViewCursor,
) (panoramaQueryRow, error) {
	if len(batch.projectIDs) == 0 {
		return panoramaQueryRow{}, errs.Conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	}
	lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("false"), authzsql.Active)
	fieldReadable := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(2), authzsql.Ref("src.admin"))

	anchorSuffix := `,
		COALESCE(mapped.group_text, trim_scale(mapped.group_num)::text, mapped.group_bool::text),
		COALESCE(mapped.sort_text, trim_scale(mapped.sort_num)::text, mapped.sort_bool::text)
	FROM source_specs src
	JOIN records r ON r.tenant_id = $1 AND r.project_id = src.project_id AND r.type_id = src.type_id AND r.id = $20::uuid
	` + sqlOpMappedKeysLateral + `
	WHERE ` + lifecycle + `
	AND (src.unrestricted OR ` + rowVisible + `)
	AND ($15::text = '' OR EXISTS (SELECT 1 FROM panorama_view_records pinned
		WHERE (pinned.tenant_id, pinned.view_id, pinned.project_id, pinned.record_id) = (r.tenant_id, $15::text, r.project_id, r.id)))
	AND ($16::text = '' OR strpos(lower(r.title), lower($16::text)) > 0)
	AND (src.source_filter IS NULL OR ` + sqlFilterNodesCTEPrefix + `src.source_filter` + sqlFilterLeafRPrefix + fieldReadable + sqlFilterLeafRBody + sqlFilterNodesRollupSuffix + `)
	AND ($17::jsonb IS NULL OR ` + sqlOpFilterEval + `)
	LIMIT 1`

	args := []any{
		subject.TenantID(), subject.MemberID(),
		batch.projectIDs, batch.typeIDs, batch.sourceIndexes, batch.unrestricted, batch.admins, batch.sourceFilters,
		batch.groupFieldIDs, batch.groupOptsJSON, batch.sortFieldIDs, batch.sortOptsJSON, batch.opColFields, batch.opColOpts,
		fixedViewID, search, opFilterJSON, groupKind, sortKind, cursor.ID,
	}
	var anchor panoramaQueryRow
	var err error
	if useTitle {
		query := sqlOpCandidatesCTESourceSpecs + ` SELECT r.id, r.created_at, (lower(r.title) COLLATE "C")` + anchorSuffix
		err = tx.QueryRowContext(ctx, query, args...).Scan(&anchor.item.ID, &anchor.item.CreatedAt, &anchor.titleKey, &anchor.groupValue, &anchor.sortValue)
	} else {
		query := sqlOpCandidatesCTESourceSpecs + ` SELECT r.id, r.created_at, ''::text` + anchorSuffix
		err = tx.QueryRowContext(ctx, query, args...).Scan(&anchor.item.ID, &anchor.item.CreatedAt, &anchor.titleKey, &anchor.groupValue, &anchor.sortValue)
	}
	if errors.Is(err, sql.ErrNoRows) || (err == nil && panoramaAnchorChecksum(anchor) != cursor.Anchor) {
		return panoramaQueryRow{}, errs.Conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	}
	if err != nil {
		return panoramaQueryRow{}, err
	}
	anchor.item.CreatedAt = anchor.item.CreatedAt.UTC()
	return anchor, nil
}

func scanOperationPanoramaRow(row platformdb.RowScanner) (panoramaQueryRow, error) {
	var result panoramaQueryRow
	var assignees []byte
	if err := row.Scan(
		&result.item.ID, &result.item.TypeID, &result.item.Title, &result.item.Status, &result.item.Revision,
		&result.item.CreatedAt, &result.titleKey, &assignees, &result.item.BusinessLineID,
		&result.source, &result.groupValue, &result.sortValue,
	); err != nil {
		return panoramaQueryRow{}, err
	}
	result.item.Values = map[string]json.RawMessage{}
	if err := json.Unmarshal(assignees, &result.item.AssigneeIDs); err != nil {
		return panoramaQueryRow{}, err
	}
	result.item.CreatedAt = result.item.CreatedAt.UTC()
	return result, nil
}

func panoramaAnchorChecksum(row panoramaQueryRow) string {
	// Bind only a digest to the cursor. Text keys can be too long for a cursor,
	// and each continued query must reauthorize the anchor before reading them.
	raw, _ := json.Marshal([]any{row.item.CreatedAt.UTC(), row.titleKey, row.groupValue, row.sortValue})
	return recordQueryChecksum(raw)
}

func encodePanoramaOperationCursor(scope, state string, row panoramaQueryRow, projectID string) (string, error) {
	return encodePanoramaCursor(panoramaViewCursor{
		Version: panoramaAnchorCursorVersion, Scope: scope, State: state, ProjectID: projectID, ID: row.item.ID,
		Anchor: panoramaAnchorChecksum(row),
	})
}

func decodePanoramaOperationCursor(raw, scope, state string, recordAnchor bool) (panoramaViewCursor, error) {
	cursor, err := readPanoramaViewCursor(raw, scope, state, panoramaAnchorCursorVersion)
	if err != nil || raw == "" {
		return cursor, err
	}
	if (recordAnchor && !validWorkItemID(cursor.ID)) || cursor.At != nil || cursor.Title != nil || len(cursor.Anchor) != len(recordQueryChecksum(nil)) {
		return panoramaViewCursor{}, errs.Invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	}
	return cursor, nil
}
