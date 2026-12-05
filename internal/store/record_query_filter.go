package store

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type RecordQueryFilter struct {
	All           []RecordQueryFilter `json:"all,omitempty"`
	Any           []RecordQueryFilter `json:"any,omitempty"`
	FieldID       string              `json:"fieldId,omitempty"`
	Operator      string              `json:"operator,omitempty"`
	Value         json.RawMessage     `json:"value,omitempty"`
	AnchorFieldID string              `json:"anchorFieldId,omitempty"`
}

func invalidRecordFilter(message string) error { return invalid("invalid_record_filter", message) }

func normalizeRecordQueryFilter(input *RecordQueryFilter) (*RecordQueryFilter, error) {
	return normalizeRecordQueryFilterWithAnchor(input, false)
}

func normalizeRecordQueryFilterWithAnchor(input *RecordQueryFilter, allowAnchor bool) (*RecordQueryFilter, error) {
	if input == nil {
		return nil, nil
	}
	nodes := 0
	result, err := normalizeRecordFilterNode(*input, 1, &nodes, allowAnchor)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func normalizeRecordFilterNode(input RecordQueryFilter, depth int, nodes *int, allowAnchor bool) (RecordQueryFilter, error) {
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
			group[i], err = normalizeRecordFilterNode(child, depth+1, nodes, allowAnchor)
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
		if !allowAnchor || !validRelatedViewAnchorOperand(input.AnchorFieldID, input.Operator, input.Value) {
			return RecordQueryFilter{}, invalidRelatedViewAnchorOperand()
		}
		return input, nil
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

// The input is a valid JSON number. Keep the same exact decimal in the query
// fingerprint and PostgreSQL by normalizing the coefficient and base-ten exponent.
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
	// PostgreSQL numeric can store at most 131072 integer and 16383 fractional digits.
	if int64(len(significant))+exponent > 131072 || exponent < -16383 {
		return nil, invalidRecordFilter("筛选数字超出支持范围")
	}
	if exponent == 0 {
		return json.RawMessage(sign + significant), nil
	}
	return json.RawMessage(sign + significant + "e" + strconv.FormatInt(exponent, 10)), nil
}

type recordFilterField struct {
	kind    string
	formula bool
	options []string
}

type recordFormulaQueryPredicateMode uint8

const (
	recordFilterNative recordFormulaQueryPredicateMode = iota
	recordFilterCandidate
	recordFilterComputed
)

func buildRecordQueryFilter(ctx context.Context, access recordAccess, filter *RecordQueryFilter, typeIDs []string, query *recordQueryStatement) (string, error) {
	if filter == nil {
		return "", nil
	}
	fields, err := loadRecordFilterFields(ctx, access, typeIDs, collectRecordFilterFields(*filter, nil))
	if err != nil {
		return "", err
	}
	return recordQueryFilterPredicate(filter, fields, query, recordFilterNative)
}

func loadRecordFilterFields(ctx context.Context, access recordAccess, typeIDs []string, fieldIDs []string) (map[string]recordFilterField, error) {
	if len(typeIDs) != 1 {
		return nil, invalid("record_filter_requires_type", "按字段筛选时必须选择一个工作项类型")
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT f.id, f.kind, COALESCE(f.formula->>'resultKind',''), COALESCE((
		SELECT jsonb_agg(o.id) FROM field_options o WHERE (o.tenant_id, o.project_id, o.type_id, o.field_id)
			= (f.tenant_id, f.project_id, f.type_id, f.id)), '[]'::jsonb)
		FROM field_defs f JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (f.tenant_id, f.project_id, f.type_id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3) AND f.id = ANY($4::text[])
		AND ($6::boolean OR cardinality(kind.read_group_ids) = 0 OR `+
		authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(5), authzsql.GroupIDsColumn(authzsql.Table("kind")))+`)`,
		access.actor.TenantID, access.projectID, typeIDs[0], fieldIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := make(map[string]recordFilterField, len(fieldIDs))
	for rows.Next() {
		var id, resultKind string
		var field recordFilterField
		var options []byte
		if err := rows.Scan(&id, &field.kind, &resultKind, &options); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(options, &field.options); err != nil {
			return nil, err
		}
		if field.kind == formulaFieldKind {
			field.formula = true
			if isFormulaResultKind(resultKind) {
				field.kind = resultKind
			}
		}
		fields[id] = field
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return fields, nil
}

func recordQueryFilterPredicate(filter *RecordQueryFilter, fields map[string]recordFilterField, query *recordQueryStatement,
	mode recordFormulaQueryPredicateMode,
) (string, error) {
	if filter == nil {
		return "", nil
	}
	return recordFilterPredicateInMode(*filter, fields, query.bind, query.fieldReadableSQL("filter_field"), mode)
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

func cloneRecordFilter(filter *RecordQueryFilter, rewriteField func(string) string) *RecordQueryFilter {
	if filter == nil {
		return nil
	}
	copy := *filter
	if rewriteField != nil {
		if copy.FieldID != "" {
			copy.FieldID = rewriteField(copy.FieldID)
		}
		if copy.AnchorFieldID != "" {
			copy.AnchorFieldID = rewriteField(copy.AnchorFieldID)
		}
	}
	copy.Value = slices.Clone(copy.Value)
	copy.All = slices.Clone(copy.All)
	for i := range copy.All {
		copy.All[i] = *cloneRecordFilter(&copy.All[i], rewriteField)
	}
	copy.Any = slices.Clone(copy.Any)
	for i := range copy.Any {
		copy.Any[i] = *cloneRecordFilter(&copy.Any[i], rewriteField)
	}
	return &copy
}

func recordFilterPredicate(filter RecordQueryFilter, fields map[string]recordFilterField, bind func(any) string) (string, error) {
	return recordFilterPredicateWithReadAccess(filter, fields, bind, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)))
}

func recordFilterPredicateWithReadAccess(filter RecordQueryFilter, fields map[string]recordFilterField, bind func(any) string, readableSQL string) (string, error) {
	return recordFilterPredicateInMode(filter, fields, bind, readableSQL, recordFilterNative)
}

func recordFilterPredicateInMode(filter RecordQueryFilter, fields map[string]recordFilterField, bind func(any) string, readableSQL string,
	mode recordFormulaQueryPredicateMode,
) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, operator := filter.All, " AND "
		if filter.Any != nil {
			children, operator = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for _, child := range children {
			predicate, err := recordFilterPredicateInMode(child, fields, bind, readableSQL, mode)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, operator) + ")", nil
	}
	field, ok := fields[filter.FieldID]
	if !ok {
		return "", invalidRecordFilter("字段不属于当前工作项类型")
	}
	if filter.AnchorFieldID != "" {
		return "FALSE", nil
	}
	if field.formula && mode == recordFilterNative {
		return "", invalidRecordFilter("此筛选范围不支持公式字段")
	}
	jsonKind, value, err := recordFilterOperand(filter, field)
	if err != nil {
		return "", err
	}
	if field.formula && mode == recordFilterCandidate {
		return "true", nil
	}
	fieldParam := bind(filter.FieldID) + "::text"
	data := "r.attributes"
	if field.formula {
		data = "computed.values"
	}
	raw := "(" + data + "->" + fieldParam + ")"
	text := "(" + data + "->>" + fieldParam + ")"
	test := recordFilterValuePredicate(field.kind, filter.Operator, jsonKind, raw, text, value, bind)
	if field.formula {
		// The map contains a key for an authorized empty value, and omits it
		// for every unavailable result. Neither emptiness nor inequality
		// may let an unavailable value satisfy a filter.
		return `((computed.values ? ` + fieldParam + `) AND (` + test + `))`, nil
	}
	// Guard each leaf separately so OR cannot use an unreadable value as a match.
	return `(EXISTS (SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
			= (r.tenant_id, r.project_id, r.type_id, ` + fieldParam + `)
		AND (` + readableSQL + `))
		AND (` + test + `))`, nil
}

func recordFilterValuePredicate(fieldKind, operator, jsonKind, raw, text, value string, bind func(any) string) string {
	typed := "jsonb_typeof(" + raw + ") = '" + jsonKind + "'"
	set := typed
	empty := ""
	if fieldKind == "text" || fieldKind == "rich_text" {
		empty = `'""'::jsonb`
	} else if jsonKind == "array" {
		empty = `'[]'::jsonb`
	}
	if empty != "" {
		set += " AND " + raw + " <> " + empty
	}
	var test string
	switch operator {
	case "is_empty":
		test = raw + " IS NULL OR " + raw + " = 'null'::jsonb"
		if empty != "" {
			test += " OR " + raw + " = " + empty
		}
	case "is_set":
		test = set
	case "eq":
		test = typed + " AND " + raw + " = " + bind(value) + "::jsonb"
	case "ne":
		test = set + " AND " + raw + " <> " + bind(value) + "::jsonb"
	case "contains":
		if jsonKind == "array" {
			test = typed + " AND " + raw + " ? " + bind(value) + "::text"
		} else {
			test = typed + " AND strpos(lower(" + text + "), lower(" + bind(value) + "::text)) > 0"
		}
	default:
		comparison := map[string]string{"lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[operator]
		if fieldKind == "date" {
			test = typed + " AND " + text + ` COLLATE "C" ` + comparison + ` (` + bind(value) + `::text COLLATE "C")`
		} else {
			test = typed + " AND " + raw + " " + comparison + " " + bind(value) + "::jsonb"
		}
	}
	return test
}

func recordFilterOperand(filter RecordQueryFilter, field recordFilterField) (kind, value string, err error) {
	switch field.kind {
	case "text", "rich_text", "select", "date", "url", "member":
		kind = "string"
	case "number", "boolean":
		kind = field.kind
	case "percentage":
		kind = "number"
	case "multi_select", "multi_member", "tags":
		kind = "array"
	case attachmentFieldKind:
		if filter.Operator == "is_empty" || filter.Operator == "is_set" {
			return "array", "", nil
		}
		return "", "", invalidRecordFilter("附件字段支持为空和有值条件")
	case compoundFieldKind:
		if filter.Operator == "is_empty" || filter.Operator == "is_set" {
			return "array", "", nil
		}
		return "", "", invalidRecordFilter("复合字段支持为空和有值条件")
	case formulaFieldKind:
		return "", "", invalidRecordFilter("公式字段目前不支持服务端筛选")
	case "date_range":
		kind = "object"
	default:
		return "", "", invalidRecordFilter("字段类型不支持筛选")
	}
	comparisonKind := field.kind
	textOperand := false
	switch filter.Operator {
	case "is_empty", "is_set":
		return kind, "", nil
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
				return "", "", invalidRecordFilter("标签包含条件须使用一个有效标签")
			}
			return kind, label, nil
		default:
			return "", "", invalidRecordFilter("包含条件只支持文本、网址和多值字段")
		}
	case "lt", "lte", "gt", "gte":
		if field.kind != "number" && field.kind != "percentage" && field.kind != "date" {
			return "", "", invalidRecordFilter("大小比较只支持数字、百分比和日期字段")
		}
		textOperand = field.kind == "date"
	case "eq", "ne":
	default:
		return "", "", invalidRecordFilter("筛选运算符不受支持")
	}
	if len(filter.Value) == 0 {
		return "", "", invalidRecordFilter("筛选比较值不能为空")
	}
	value = string(filter.Value)
	if comparisonKind == "number" {
		// Preserve the full PostgreSQL decimal range for numeric filters.
		if value[0] != '-' && (value[0] < '0' || value[0] > '9') {
			return "", "", invalidRecordFilter("筛选比较值须为数字")
		}
	} else {
		definition := Field{Kind: comparisonKind}
		for _, id := range field.options {
			definition.Options = append(definition.Options, Option{ID: id})
		}
		if err := validateSnapshotFieldValue(definition, filter.Value); err != nil {
			return "", "", invalidRecordFilter("筛选比较值与字段类型或当前选项不匹配")
		}
	}
	if textOperand {
		if err := json.Unmarshal(filter.Value, &value); err != nil {
			return "", "", invalidRecordFilter("筛选比较值须为文本或标识")
		}
	}
	return kind, value, nil
}
