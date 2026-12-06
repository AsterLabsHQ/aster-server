package panorama

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/platform/errs"
)

func invalidRecordFilter(message string) error {
	return errs.Invalid("invalid_record_filter", message)
}

func normalizeRecordQueryFilter(input *RecordQueryFilter) (*RecordQueryFilter, error) {
	if input == nil {
		return nil, nil
	}
	nodes := 0
	result, err := normalizeRecordFilterNode(*input, 1, &nodes)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func normalizeRecordFilterNode(input RecordQueryFilter, depth int, nodes *int) (RecordQueryFilter, error) {
	(*nodes)++
	if depth > 4 || *nodes > 32 {
		return RecordQueryFilter{}, invalidRecordFilter("筛选条件最多 4 层、32 个节点")
	}
	if input.All != nil || input.Any != nil {
		if (input.All != nil && input.Any != nil) || input.FieldID != "" || input.Operator != "" || input.Value != nil || input.AnchorFieldID != "" {
			return RecordQueryFilter{}, invalidRecordFilter("每个筛选节点只能是一个条件组或字段条件")
		}
		children, target := input.All, &input.All
		if input.Any != nil {
			children, target = input.Any, &input.Any
		}
		if len(children) == 0 || len(children) > 32-*nodes {
			return RecordQueryFilter{}, invalidRecordFilter("筛选条件组不能为空或超出节点数量上限")
		}
		group := make([]RecordQueryFilter, len(children))
		for i, child := range children {
			var err error
			group[i], err = normalizeRecordFilterNode(child, depth+1, nodes)
			if err != nil {
				return RecordQueryFilter{}, err
			}
		}
		*target = group
		return input, nil
	}
	if !configIdentifier.MatchString(input.FieldID) {
		return RecordQueryFilter{}, invalidRecordFilter("字段筛选条件需要有效的字段标识")
	}
	if input.AnchorFieldID != "" {
		return RecordQueryFilter{}, errs.Invalid("invalid_related_view_filter", "关联视图锚点筛选条件无效")
	}
	switch input.Operator {
	case "is_empty", "is_set":
		if input.Value != nil {
			return RecordQueryFilter{}, invalidRecordFilter("为空和有值条件无需提供比较值")
		}
	case "eq", "ne", "lt", "lte", "gt", "gte", "contains":
		var err error
		input.Value, err = normalizeRecordFilterValue(input.Value)
		if err != nil {
			return RecordQueryFilter{}, err
		}
	default:
		return RecordQueryFilter{}, invalidRecordFilter("筛选运算符不受支持")
	}
	return input, nil
}

func normalizeRecordFilterValue(raw json.RawMessage) (json.RawMessage, error) {
	value := bytes.TrimSpace(raw)
	if !validFieldJSON(value) {
		return nil, invalidRecordFilter("筛选比较值必须是有效的 JSON")
	}
	switch value[0] {
	case '"':
		var str string
		if err := json.Unmarshal(value, &str); err != nil || strings.ContainsRune(str, 0) {
			return nil, invalidRecordFilter("筛选文本值无效")
		}
		return json.Marshal(str)
	case 't', 'f':
		return bytes.Clone(value), nil
	case '[':
		var entries []*string
		if json.Unmarshal(value, &entries) != nil || len(entries) > 100 {
			return nil, invalidRecordFilter("多值筛选须使用最多 100 项的文本列表")
		}
		items := make([]string, 0, len(entries))
		for _, item := range entries {
			if item == nil || strings.ContainsRune(*item, 0) {
				return nil, invalidRecordFilter("多值筛选须使用有效文本")
			}
			items = append(items, *item)
		}
		return json.Marshal(items)
	case '{':
		dates, err := parseFieldDateRange(value)
		if err != nil {
			return nil, invalidRecordFilter("日期区间筛选需要有效的开始和结束日期")
		}
		return json.Marshal(dates)
	case 'n':
		return nil, invalidRecordFilter("筛选比较值不能为 null")
	default:
		return normalizeRecordFilterNumber(string(value))
	}
}

func normalizeRecordFilterNumber(number string) (json.RawMessage, error) {
	var exponent int64
	if i := strings.IndexAny(number, "eE"); i != -1 {
		var err error
		exponent, err = strconv.ParseInt(number[i+1:], 10, 32)
		if err != nil {
			return nil, invalidRecordFilter("筛选数字超出支持范围")
		}
		number = number[:i]
	}
	sign := ""
	if strings.HasPrefix(number, "-") {
		sign, number = "-", number[1:]
	}
	whole, fraction, _ := strings.Cut(number, ".")
	exponent -= int64(len(fraction))
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return json.RawMessage("0"), nil
	}
	significant := strings.TrimRight(digits, "0")
	exponent += int64(len(digits) - len(significant))
	if int64(len(significant))+exponent > 131072 || exponent < -16383 {
		return nil, invalidRecordFilter("筛选数字超出支持范围")
	}
	if exponent == 0 {
		return json.RawMessage(sign + significant), nil
	}
	return json.RawMessage(sign + significant + "e" + strconv.FormatInt(exponent, 10)), nil
}

func collectRecordFilterFields(filter RecordQueryFilter, fields []string) []string {
	for _, child := range filter.All {
		fields = collectRecordFilterFields(child, fields)
	}
	for _, child := range filter.Any {
		fields = collectRecordFilterFields(child, fields)
	}
	if filter.FieldID != "" && !slices.Contains(fields, filter.FieldID) {
		fields = append(fields, filter.FieldID)
	}
	return fields
}

type recordFilterField struct {
	kind    string
	formula bool
	options []string
}

// compiledFilterNode is one node of a flattened, topologically indexed filter
// AST evaluated by static PostgreSQL SQL without dynamic SQL assembly.
type compiledFilterNode struct {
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

func panoramaPublicFilterFields(filter *RecordQueryFilter, fields []fieldDef) map[string]recordFilterField {
	names := collectRecordFilterFields(*filter, nil)
	filterFields := make(map[string]recordFilterField, len(names))
	for _, field := range fields {
		if field.hasReadRestrictions() || !slices.Contains(names, field.ID) {
			continue
		}
		var options []string
		for _, option := range field.Options {
			options = append(options, option.ID)
		}
		filterFields[field.ID] = recordFilterField{kind: field.Kind, options: options}
	}
	return filterFields
}

func validPanoramaFilter(filter *RecordQueryFilter, fields []fieldDef) bool {
	if filter == nil {
		return true
	}
	_, err := compileSourceFilter(*filter, fields)
	return err == nil
}

func compileSourceFilter(filter RecordQueryFilter, catalogFields []fieldDef) ([]compiledFilterNode, error) {
	return compileFilterNodes(filter, panoramaPublicFilterFields(&filter, catalogFields))
}

func compileSourceFilterJSON(filter *RecordQueryFilter, catalogFields []fieldDef) (any, error) {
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

func compileFilterNodes(filter RecordQueryFilter, fields map[string]recordFilterField) ([]compiledFilterNode, error) {
	var nodes []compiledFilterNode
	var visit func(node RecordQueryFilter, parent, depth int) error
	visit = func(node RecordQueryFilter, parent, depth int) error {
		idx := len(nodes)
		if node.All != nil || node.Any != nil {
			op := "all"
			children := node.All
			if node.Any != nil {
				op = "any"
				children = node.Any
			}
			nodes = append(nodes, compiledFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := visit(child, idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		field, ok := fields[node.FieldID]
		if !ok {
			return invalidRecordFilter("字段不属于当前工作项类型")
		}
		if node.AnchorFieldID != "" {
			nodes = append(nodes, compiledFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: "false"})
			return nil
		}
		if field.formula {
			return invalidRecordFilter("此筛选范围不支持公式字段")
		}
		jsonKind, valueRaw, valueText, err := recordFilterOperand(node, field)
		if err != nil {
			return err
		}
		nodes = append(nodes, compiledFilterNode{
			Idx:       idx,
			Parent:    parent,
			Depth:     depth,
			Op:        "leaf",
			FieldID:   node.FieldID,
			FieldKind: field.kind,
			JSONKind:  jsonKind,
			Operator:  node.Operator,
			Value:     valueRaw,
			ValueText: valueText,
		})
		return nil
	}
	if err := visit(filter, -1, 1); err != nil {
		return nil, err
	}
	return nodes, nil
}

func recordFilterOperand(filter RecordQueryFilter, field recordFilterField) (jsonKind string, valueRaw json.RawMessage, valueText string, err error) {
	switch field.kind {
	case "text", "rich_text", "select", "date", "url", "member":
		jsonKind = "string"
	case "number", "boolean":
		jsonKind = field.kind
	case "percentage":
		jsonKind = "number"
	case "multi_select", "multi_member", "tags":
		jsonKind = "array"
	case attachmentFieldKind:
		if filter.Operator == "is_empty" || filter.Operator == "is_set" {
			return "array", nil, "", nil
		}
		return "", nil, "", invalidRecordFilter("附件字段支持为空和有值条件")
	case compoundFieldKind:
		if filter.Operator == "is_empty" || filter.Operator == "is_set" {
			return "array", nil, "", nil
		}
		return "", nil, "", invalidRecordFilter("复合字段支持为空和有值条件")
	case formulaFieldKind:
		return "", nil, "", invalidRecordFilter("公式字段目前不支持服务端筛选")
	case "date_range":
		jsonKind = "object"
	default:
		return "", nil, "", invalidRecordFilter("字段类型不支持筛选")
	}
	comparisonKind := field.kind
	textOperand := false
	switch filter.Operator {
	case "is_empty", "is_set":
		return jsonKind, nil, "", nil
	case "contains":
		textOperand = true
		switch field.kind {
		case "text", "url":
			comparisonKind = "text"
		case "rich_text":
			comparisonKind = "rich_text"
		case "multi_select":
			comparisonKind = "select"
		case "multi_member":
			comparisonKind = "member"
		case "tags":
			var label string
			if json.Unmarshal(filter.Value, &label) != nil || !validTagLabel(label) {
				return "", nil, "", invalidRecordFilter("标签包含条件须使用一个有效标签")
			}
			return jsonKind, nil, label, nil
		default:
			return "", nil, "", invalidRecordFilter("包含条件只支持文本、网址和多值字段")
		}
	case "lt", "lte", "gt", "gte":
		if field.kind != "number" && field.kind != "percentage" && field.kind != "date" {
			return "", nil, "", invalidRecordFilter("大小比较只支持数字、百分比和日期字段")
		}
		textOperand = field.kind == "date"
	case "eq", "ne":
	default:
		return "", nil, "", invalidRecordFilter("筛选运算符不受支持")
	}
	if len(filter.Value) == 0 {
		return "", nil, "", invalidRecordFilter("筛选比较值不能为空")
	}
	raw := string(filter.Value)
	if comparisonKind == "number" {
		if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
			return "", nil, "", invalidRecordFilter("筛选比较值须为数字")
		}
	} else {
		definition := fieldDef{Kind: comparisonKind}
		for _, id := range field.options {
			definition.Options = append(definition.Options, optionDef{ID: id})
		}
		if err := validateSnapshotFieldValue(definition, filter.Value); err != nil {
			return "", nil, "", invalidRecordFilter("筛选比较值与字段类型或当前选项不匹配")
		}
	}
	if textOperand {
		if err := json.Unmarshal(filter.Value, &valueText); err != nil {
			return "", nil, "", invalidRecordFilter("筛选比较值须为文本或标识")
		}
		return jsonKind, nil, valueText, nil
	}
	return jsonKind, bytes.Clone(filter.Value), "", nil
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
