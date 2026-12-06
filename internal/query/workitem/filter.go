package workitem

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
	platformdb "ones.local/backend/internal/platform/db"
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
	if len(ids) > maxCount {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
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

func configText(text string, limit int) bool {
	return text != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= limit && !strings.ContainsRune(text, 0)
}

func validScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

func validFieldJSON(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && validFieldJSONEscapes(raw)
}

func validFieldJSONEscapes(raw []byte) bool {
	for {
		index := bytes.IndexByte(raw, '\\')
		if index < 0 {
			return true
		}
		raw = raw[index+1:]
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		first, _ := strconv.ParseUint(string(raw[1:5]), 16, 16)
		raw = raw[5:]
		if !utf16.IsSurrogate(rune(first)) {
			continue
		}
		if first >= 0xdc00 || len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
			return false
		}
		second, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
		if second < 0xdc00 || second > 0xdfff {
			return false
		}
		raw = raw[6:]
	}
}

func validTagLabel(value string) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= 64 &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

type fieldDateRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, error) {
	var result fieldDateRange
	badRange := errs.Invalid("invalid_field_value", "日期范围需要有效的 startDate 和 endDate，结束日期不能早于开始日期")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return result, badRange
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return result, badRange
		}
		var dest *string
		switch key {
		case "startDate":
			dest = &result.StartDate
		case "endDate":
			dest = &result.EndDate
		default:
			return result, badRange
		}
		if *dest != "" || decoder.Decode(dest) != nil || *dest == "" || !validScheduleDate(*dest) {
			return result, badRange
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return result, badRange
	}
	if _, err := decoder.Token(); err != io.EOF {
		return result, badRange
	}
	if result.StartDate == "" || result.EndDate == "" || result.StartDate > result.EndDate {
		return result, badRange
	}
	return result, nil
}

func validFieldDecimal(value json.Number, percentage bool) bool {
	if !percentage {
		if _, err := value.Float64(); err != nil {
			return false
		}
	}
	number := string(value)
	var exponent int64
	if i := strings.IndexAny(number, "eE"); i >= 0 {
		var err error
		exponent, err = strconv.ParseInt(number[i+1:], 10, 31)
		if err != nil || exponent == 1<<30-1 {
			return false
		}
		number = number[:i]
	}
	negative := strings.HasPrefix(number, "-")
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(number, "-"), ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	scale := int64(len(fraction)) - exponent
	integerDigits := int64(len(digits)) - scale
	if scale > 16383 || (digits != "" && integerDigits > 131072) {
		return false
	}
	if !percentage || digits == "" {
		return true
	}
	return !negative && (integerDigits < 3 || (integerDigits == 3 && strings.TrimRight(digits, "0") == "1"))
}

func validFieldURL(value string) bool {
	if strings.ContainsFunc(value, func(r rune) bool { return r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Opaque != "" || parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	if strings.HasPrefix(parsed.Host, "[") {
		address, err := netip.ParseAddr(parsed.Hostname())
		if err != nil || !address.Is6() || address.Zone() != "" {
			return false
		}
	}
	if port := parsed.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}
	return true
}

func validateFilterFieldValue(kind string, options []string, raw json.RawMessage) error {
	if kind == "tags" {
		var entries []*string
		if !validFieldJSON(raw) || json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > 20 {
			return errs.Invalid("invalid_field_value", "标签字段需要最多 20 个有效标签")
		}
		seen := make(map[string]bool, len(entries))
		for _, item := range entries {
			if item == nil || !validTagLabel(*item) || seen[*item] {
				return errs.Invalid("invalid_field_value", "标签字段包含无效或重复标签")
			}
			seen[*item] = true
		}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if !validFieldJSON(raw) || decoder.Decode(&value) != nil {
		return errs.Invalid("invalid_field_value", "字段值不是有效的 JSON")
	}
	str, isString := value.(string)
	switch kind {
	case "text":
		if !isString || strings.ContainsRune(str, 0) {
			return errs.Invalid("invalid_field_value", "文本字段需要文本值")
		}
	case "rich_text":
		if !isString || len(str) > maxRichTextBytes || strings.ContainsFunc(str, func(r rune) bool {
			return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
		}) {
			return errs.Invalid("invalid_field_value", "Markdown 源文本无效")
		}
	case "number", "percentage":
		number, ok := value.(json.Number)
		if !ok || !validFieldDecimal(number, kind == "percentage") {
			return errs.Invalid("invalid_field_value", "数字字段需要有效数字")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return errs.Invalid("invalid_field_value", "开关字段需要布尔值")
		}
	case "select":
		if !isString || strings.ContainsRune(str, 0) {
			return errs.Invalid("invalid_field_value", "选择字段需要选项标识")
		}
		if !slices.Contains(options, str) {
			return errs.Invalid("invalid_field_option", "字段选项无效")
		}
	case "member":
		if !isString || !configIdentifier.MatchString(str) {
			return errs.Invalid("invalid_field_value", "成员字段需要有效的成员标识")
		}
	case "multi_select", "multi_member":
		var ids []string
		if json.Unmarshal(raw, &ids) != nil || ids == nil || !validDefinitionIDs(ids, 100) {
			return errs.Invalid("invalid_field_value", "多值字段需要由最多 100 个不同标识组成的数组")
		}
		if kind == "multi_select" {
			for _, id := range ids {
				if !slices.Contains(options, id) {
					return errs.Invalid("invalid_field_option", "字段选项无效")
				}
			}
		}
	case "date":
		if !isString || str == "" || !validScheduleDate(str) {
			return errs.Invalid("invalid_field_value", "日期字段需要有效的 YYYY-MM-DD 日期")
		}
	case "date_range":
		if _, err := parseFieldDateRange(raw); err != nil {
			return err
		}
	case "url":
		if !isString || !validFieldURL(str) {
			return errs.Invalid("invalid_field_value", "链接字段需要有效的 HTTP 或 HTTPS 绝对链接")
		}
	default:
		return errs.Invalid("invalid_field_kind", "字段类型无效")
	}
	return nil
}
