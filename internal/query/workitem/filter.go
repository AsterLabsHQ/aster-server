package workitem

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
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
	return validate.NormalizeFilterNumberRaw(number)
}

func normalizeRecordFormulaSort(sort *RecordFormulaSort) error {
	if sort != nil && (!configIdentifier.MatchString(sort.FieldID) || (sort.Direction != "asc" && sort.Direction != "desc")) {
		return errs.Invalid("invalid_record_query", "公式排序须指定有效字段和方向")
	}
	return nil
}

func combinedRecordQueryFilter(saved, requested *RecordQueryFilter) *RecordQueryFilter {
	if saved == nil {
		return requested
	}
	if requested == nil {
		return saved
	}
	return &RecordQueryFilter{All: []RecordQueryFilter{*saved, *requested}}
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

type filterCompileMode uint8

const (
	filterModeNative filterCompileMode = iota
	filterModeCandidate
	filterModeComputed
)

type compiledFilterNode struct {
	Idx       int             `json:"idx"`
	Parent    int             `json:"parent"`
	Depth     int             `json:"depth"`
	Op        string          `json:"op"`
	Formula   bool            `json:"formula,omitempty"`
	FieldID   string          `json:"fieldId,omitempty"`
	FieldKind string          `json:"fieldKind,omitempty"`
	JSONKind  string          `json:"jsonKind,omitempty"`
	Operator  string          `json:"operator,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	ValueText string          `json:"valueText,omitempty"`
}

func loadRecordFilterFields(ctx context.Context, access readAccess, typeIDs []string, fieldIDs []string) (map[string]recordFilterField, error) {
	if len(typeIDs) != 1 {
		return nil, errs.Invalid("record_filter_requires_type", "按字段筛选时必须选择一个工作项类型")
	}
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"),
		authzsql.Ref("kind.project_id"),
		authzsql.Param(5),
		authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	query := `SELECT f.id, f.kind, COALESCE(f.formula->>'resultKind',''), COALESCE((
		SELECT jsonb_agg(o.id) FROM field_options o WHERE (o.tenant_id, o.project_id, o.type_id, o.field_id)
			= (f.tenant_id, f.project_id, f.type_id, f.id)), '[]'::jsonb)
		FROM field_defs f JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (f.tenant_id, f.project_id, f.type_id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3) AND f.id = ANY($4::text[])
		AND ($6::boolean OR cardinality(kind.read_group_ids) = 0 OR ` + groupGrant + `)`
	rows, err := access.tx.QueryContext(ctx, query, access.tenantID(), access.projectID, typeIDs[0], fieldIDs, access.memberID(), access.admin)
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

func compileFilterNode(filter RecordQueryFilter, fields map[string]recordFilterField, mode filterCompileMode) ([]compiledFilterNode, error) {
	var nodes []compiledFilterNode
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
			nodes = append(nodes, compiledFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := walk(child, idx, depth+1); err != nil {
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
		if field.formula && mode == filterModeNative {
			return invalidRecordFilter("此筛选范围不支持公式字段")
		}
		jsonKind, valueRaw, valueText, err := recordFilterOperand(node, field)
		if err != nil {
			return err
		}
		if field.formula && mode == filterModeCandidate {
			nodes = append(nodes, compiledFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: "true"})
			return nil
		}
		nodes = append(nodes, compiledFilterNode{
			Idx:       idx,
			Parent:    parent,
			Depth:     depth,
			Op:        "leaf",
			Formula:   field.formula,
			FieldID:   node.FieldID,
			FieldKind: field.kind,
			JSONKind:  jsonKind,
			Operator:  node.Operator,
			Value:     valueRaw,
			ValueText: valueText,
		})
		return nil
	}
	if err := walk(filter, -1, 1); err != nil {
		return nil, err
	}
	return nodes, nil
}

// extractFlatAndLeaves detects whether compiled native filter nodes form a pure
// conjunction (a single leaf or a tree of nested `all` groups containing only
// leaves and `true` nodes). Flat conjunctions execute with short-circuiting
// `NOT EXISTS` in PostgreSQL without building multi-level rollup CTEs.
func extractFlatAndLeaves(nodes []compiledFilterNode) ([]compiledFilterNode, bool) {
	if len(nodes) == 0 {
		return nil, false
	}
	leaves := make([]compiledFilterNode, 0, len(nodes))
	for _, n := range nodes {
		switch n.Op {
		case "all", "true":
			continue
		case "leaf":
			if n.Formula {
				return nil, false
			}
			leaves = append(leaves, n)
		default:
			return nil, false
		}
	}
	return leaves, true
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
	rawStr := string(filter.Value)
	if comparisonKind == "number" {
		if rawStr[0] != '-' && (rawStr[0] < '0' || rawStr[0] > '9') {
			return "", nil, "", invalidRecordFilter("筛选比较值须为数字")
		}
	} else {
		if err := validateFilterFieldValue(comparisonKind, field.options, filter.Value); err != nil {
			return "", nil, "", invalidRecordFilter("筛选比较值与字段类型或当前选项不匹配")
		}
	}
	if textOperand {
		if err := json.Unmarshal(filter.Value, &valueText); err != nil {
			return "", nil, "", invalidRecordFilter("筛选比较值须为文本或标识")
		}
		return jsonKind, nil, valueText, nil
	}
	return jsonKind, slices.Clone(filter.Value), "", nil
}

// Business line directory & filter helpers.

type businessLineDef struct {
	ID         string
	ParentID   string
	RoutingKey string
	Position   int
	Active     bool
}

type businessLineDirectory struct {
	Revision int64
	Items    []businessLineDef
}

func normalizeBusinessLineFilter(input *BusinessLineFilter) (*BusinessLineFilter, error) {
	if input == nil {
		return nil, nil
	}
	lineIDs, err := normalizeRecordQueryIDs(input.LineIDs, maxBusinessLineFilterSelectors)
	if err != nil {
		return nil, errs.Invalid("invalid_business_line_filter", "请选择至多 40 条有效的业务线")
	}
	keys, err := normalizeRecordQueryIDs(input.RoutingKeys, maxBusinessLineFilterSelectors)
	if err != nil {
		return nil, errs.Invalid("invalid_business_line_filter", "请选择至多 40 个有效的路由键")
	}
	hasSelectors := len(lineIDs) != 0 || len(keys) != 0
	if len(lineIDs) != 0 && len(keys) != 0 || !hasSelectors && (!input.IncludeUnassigned || input.IncludeDescendants) {
		return nil, errs.Invalid("invalid_business_line_filter", "业务线条件须使用业务线或路由键，或仅选择未分配")
	}
	return &BusinessLineFilter{
		LineIDs:            lineIDs,
		RoutingKeys:        keys,
		IncludeDescendants: input.IncludeDescendants,
		IncludeUnassigned:  input.IncludeUnassigned,
	}, nil
}

func businessLineFilterUsesDirectory(filter *BusinessLineFilter) bool {
	return filter != nil && (len(filter.RoutingKeys) != 0 || filter.IncludeDescendants)
}

func businessLineFilterMatchingIDs(filter *BusinessLineFilter, directory businessLineDirectory) []string {
	if !businessLineFilterUsesDirectory(filter) {
		return filter.LineIDs
	}
	selected := make(map[string]bool, len(directory.Items))
	ids := make([]string, 0)
	for _, line := range directory.Items {
		if slices.Contains(filter.LineIDs, line.ID) || slices.Contains(filter.RoutingKeys, line.RoutingKey) ||
			(filter.IncludeDescendants && selected[line.ParentID]) {
			selected[line.ID] = true
			ids = append(ids, line.ID)
		}
	}
	return ids
}

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (businessLineDirectory, error) {
	var spaceID string
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT p.space_id, COALESCE(d.revision, 0)
		FROM projects p
		LEFT JOIN space_business_line_directories d ON (d.tenant_id, d.space_id) = (p.tenant_id, p.space_id)
		WHERE (p.tenant_id, p.id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID, &revision); err != nil {
		return businessLineDirectory{}, err
	}
	if revision == 0 {
		return businessLineDirectory{Revision: 0, Items: []businessLineDef{}}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(parent_id, ''), COALESCE(routing_key, ''), sort_position, active
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2) ORDER BY sort_position, id`, tenantID, spaceID)
	if err != nil {
		return businessLineDirectory{}, err
	}
	definitions, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (businessLineDef, error) {
		var item businessLineDef
		err := row.Scan(&item.ID, &item.ParentID, &item.RoutingKey, &item.Position, &item.Active)
		return item, err
	})
	if err != nil {
		return businessLineDirectory{}, err
	}
	ordered, err := orderBusinessLineTree(definitions)
	if err != nil {
		return businessLineDirectory{}, err
	}
	return businessLineDirectory{Revision: revision, Items: ordered}, nil
}

func orderBusinessLineTree(definitions []businessLineDef) ([]businessLineDef, error) {
	if len(definitions) > maxBusinessLines {
		return nil, errs.Invalid("invalid_business_line_directory", "空间最多配置 2000 条业务线")
	}
	byID := make(map[string]businessLineDef, len(definitions))
	children := make(map[string][]string, len(definitions))
	for _, line := range definitions {
		byID[line.ID] = line
		children[line.ParentID] = append(children[line.ParentID], line.ID)
	}
	for parent := range children {
		slices.SortFunc(children[parent], func(a, b string) int {
			return cmp.Or(cmp.Compare(byID[a].Position, byID[b].Position), cmp.Compare(a, b))
		})
	}
	ordered := make([]businessLineDef, 0, len(definitions))
	var visit func(parent string, depth int) error
	visit = func(parent string, depth int) error {
		if depth > maxBusinessLineDepth {
			return errs.Invalid("invalid_business_line_directory", "业务线层级最多 32 层")
		}
		for _, id := range children[parent] {
			ordered = append(ordered, byID[id])
			if err := visit(id, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit("", 1); err != nil {
		return nil, err
	}
	return ordered, nil
}

// Pure field value validation helpers (exact parity with internal/store).

func validDefinitionIDs(ids []string, maxCount int) bool {
	return validate.ValidDefinitionIDs(ids, maxCount)
}

func validRecordIDs(ids []string, maxCount int) bool {
	if len(ids) > maxCount {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidWorkItemID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func configText(text string, limit int) bool { return validate.FilterText(text, limit) }

func validFieldJSON(raw []byte) bool { return validate.ValidFieldJSON(raw) }

func validTagLabel(value string) bool { return validate.ValidTagLabel(value) }

type fieldDateRange = validate.FieldDateRange

func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, error) {
	return validate.ParseFieldDateRange(raw)
}

func validateFilterFieldValue(kind string, options []string, raw json.RawMessage) error {
	if kind == "tags" {
		var entries []*string
		if !validate.ValidFieldJSON(raw) || json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > 20 {
			return errs.Invalid("invalid_field_value", "标签字段需要最多 20 个有效标签")
		}
		seen := make(map[string]bool, len(entries))
		for _, item := range entries {
			if item == nil || !validate.ValidTagLabel(*item) || seen[*item] {
				return errs.Invalid("invalid_field_value", "标签字段包含无效或重复标签")
			}
			seen[*item] = true
		}
		return nil
	}
	field := configmodel.Field{Kind: kind}
	for _, id := range options {
		field.Options = append(field.Options, configmodel.Option{ID: id})
	}
	return workitemkit.ValidateSnapshotFieldValue(field, raw)
}
