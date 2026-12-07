package workitem

import (
	"bytes"
	"encoding/base64"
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

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
)

const (
	attachmentFieldKind = "attachment"
	compoundFieldKind   = "compound"
	formulaFieldKind    = "formula"
	maxRichTextBytes    = 32 * 1024
)

func invalidRecordFilter(message string) error { return invalid("invalid_record_filter", message) }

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
		return RecordQueryFilter{}, invalidRecordFilter("当前工作项字段仅可用于同类型标量字段的相等比较，并且不能同时指定固定值")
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

type recordFilterField struct {
	kind    string
	options []string
}

func relatedViewFilterField(kind string, options []configmodel.Option) recordFilterField {
	field := recordFilterField{kind: kind}
	for _, option := range options {
		field.options = append(field.options, option.ID)
	}
	return field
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

func cloneRecordFilter(filter *RecordQueryFilter) *RecordQueryFilter {
	if filter == nil {
		return nil
	}
	copied := *filter
	copied.Value = slices.Clone(copied.Value)
	copied.All = slices.Clone(copied.All)
	for i := range copied.All {
		copied.All[i] = *cloneRecordFilter(&copied.All[i])
	}
	copied.Any = slices.Clone(copied.Any)
	for i := range copied.Any {
		copied.Any[i] = *cloneRecordFilter(&copied.Any[i])
	}
	return &copied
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
		if value[0] != '-' && (value[0] < '0' || value[0] > '9') {
			return "", "", invalidRecordFilter("筛选比较值须为数字")
		}
	} else {
		definition := configmodel.Field{Kind: comparisonKind}
		for _, id := range field.options {
			definition.Options = append(definition.Options, configmodel.Option{ID: id})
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

func crossSpaceRelatedFilterOperand(filter crossspacekit.CrossSpaceRelatedViewFilter) (string, string, error) {
	field := recordFilterField{kind: filter.FieldKind}
	input := RecordQueryFilter{Operator: filter.Operator, Value: filter.Value}
	if (field.kind != "select" && field.kind != "multi_select") || filter.Operator == "is_empty" || filter.Operator == "is_set" {
		return recordFilterOperand(input, field)
	}
	const optionLabelMax = 120
	if field.kind == "select" && (filter.Operator == "eq" || filter.Operator == "ne") {
		var label string
		if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
			return "string", string(filter.Value), nil
		}
	}
	if field.kind == "multi_select" {
		switch filter.Operator {
		case "eq", "ne":
			var labels []string
			if json.Unmarshal(filter.Value, &labels) == nil && labels != nil && !slices.ContainsFunc(labels, func(label string) bool {
				return !configText(label, optionLabelMax) || strings.TrimSpace(label) != label
			}) {
				return "array", string(filter.Value), nil
			}
		case "contains":
			var label string
			if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
				return "array", label, nil
			}
		}
	}
	return "", "", invalidRecordFilter("跨空间单选须比较选项名称，多选须比较选项名称列表或检查是否包含一个名称")
}

func recordValueCleared(value json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

func validFieldJSON(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && validFieldJSONEscapes(raw)
}

func validTagLabel(value string) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= 64 &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func parseTagList(raw json.RawMessage) ([]string, error) {
	badTags := invalid("invalid_field_value", "标签须为不重复的文本数组，最多 50 个，每个 1 至 64 字且首尾无空白或控制字符")
	var tags []string
	if !validFieldJSON(raw) || json.Unmarshal(raw, &tags) != nil || tags == nil || len(tags) > 50 {
		return nil, badTags
	}
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !validTagLabel(tag) || seen[tag] {
			return nil, badTags
		}
		seen[tag] = true
	}
	return tags, nil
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

func validateFieldValue(field configmodel.Field, raw json.RawMessage) (string, error) {
	if field.Kind == "tags" {
		_, err := parseTagList(raw)
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if !validFieldJSON(raw) || decoder.Decode(&value) != nil {
		return "", invalid("invalid_field_value", "字段值不是有效的 JSON")
	}
	str, isString := value.(string)
	switch field.Kind {
	case "text":
		if !isString || strings.ContainsRune(str, 0) {
			return "", invalid("invalid_field_value", "文本字段需要文本值")
		}
	case "rich_text":
		if !isString || len(str) > maxRichTextBytes || strings.ContainsFunc(str, func(r rune) bool {
			return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
		}) {
			return "", invalid("invalid_field_value", "Markdown 源文本最多 32768 字节，仅允许换行、回车和制表控制字符")
		}
	case "number", "percentage":
		number, ok := value.(json.Number)
		if !ok {
			return "", invalid("invalid_field_value", "数字字段需要数字")
		}
		if !validFieldDecimal(number, field.Kind == "percentage") {
			if field.Kind == "percentage" {
				return "", invalid("invalid_field_value", "百分比须为 0 至 100 的有效数字")
			}
			return "", invalid("invalid_field_value", "数字超出支持范围")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return "", invalid("invalid_field_value", "开关字段需要布尔值")
		}
	case "select":
		if !isString || strings.ContainsRune(str, 0) {
			return "", invalid("invalid_field_value", "选择字段需要选项标识")
		}
		return str, nil
	case "member":
		if !isString || !configIdentifier.MatchString(str) {
			return "", invalid("invalid_field_value", "成员字段需要有效的成员标识")
		}
	case "multi_select", "multi_member":
		if _, err := parseFieldIDList(raw); err != nil {
			return "", err
		}
	case "date":
		if !isString || str == "" || !validScheduleDate(str) {
			return "", invalid("invalid_field_value", "日期字段需要有效的 YYYY-MM-DD 日期")
		}
	case "date_range":
		if _, err := parseFieldDateRange(raw); err != nil {
			return "", err
		}
	case "url":
		if !isString || !validFieldURL(str) {
			return "", invalid("invalid_field_value", "链接字段需要有效的 HTTP 或 HTTPS 绝对链接")
		}
	default:
		return "", invalid("invalid_field_kind", "字段类型无效")
	}
	return "", nil
}

func validateSnapshotFieldValue(field configmodel.Field, value json.RawMessage) error {
	if _, err := validateFieldValue(field, value); err != nil {
		return err
	}
	for _, id := range choiceFieldOptions(field, value) {
		if !slices.ContainsFunc(field.Options, func(option configmodel.Option) bool { return option.ID == id }) {
			return invalid("invalid_field_option", "字段选项无效")
		}
	}
	return nil
}

func choiceFieldOptions(field configmodel.Field, value json.RawMessage) []string {
	if recordValueCleared(value) {
		return nil
	}
	switch field.Kind {
	case "select":
		var id string
		if json.Unmarshal(value, &id) == nil {
			return []string{id}
		}
	case "multi_select":
		var ids []string
		if json.Unmarshal(value, &ids) == nil {
			return ids
		}
	}
	return nil
}

func parseFieldIDList(raw json.RawMessage) ([]string, error) {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || !validDefinitionIDs(ids, 100) {
		return nil, invalid("invalid_field_value", "多值字段需要由最多 100 个不同标识组成的数组")
	}
	return ids, nil
}

type fieldDateRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, error) {
	var result fieldDateRange
	badRange := invalid("invalid_field_value", "日期范围需要有效的 startDate 和 endDate，结束日期不能早于开始日期")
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

func panoramaDisplayValue(field configmodel.Field, value json.RawMessage) (string, bool) {
	if (field.Kind == "number" || field.Kind == "percentage") && len(value) > 0 &&
		(value[0] == '-' || (value[0] >= '0' && value[0] <= '9')) {
		return string(value), true
	}
	return panoramaOptionLabel(field, value)
}

func panoramaOptionLabel(field configmodel.Field, value json.RawMessage) (string, bool) {
	var ids []string
	switch field.Kind {
	case "select":
		var id string
		if err := json.Unmarshal(value, &id); err != nil || id == "" {
			return "", false
		}
		ids = []string{id}
	case "multi_select":
		if err := json.Unmarshal(value, &ids); err != nil || len(ids) == 0 {
			return "", false
		}
	default:
		return "", false
	}
	options := indexBy(field.Options, func(option configmodel.Option) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return "", false
		}
		labels = append(labels, option.Label)
	}
	return strings.Join(labels, "、"), true
}

type recordQueryPosition struct {
	Version                       int        `json:"v"`
	Scope                         string     `json:"scope"`
	ConfigRevision                int64      `json:"configRevision"`
	ViewRevision                  string     `json:"viewRevision,omitempty"`
	BusinessLineDirectoryRevision *int64     `json:"businessLineDirectoryRevision,omitempty"`
	ID                            string     `json:"id"`
	At                            *time.Time `json:"at,omitempty"`
	Title                         *string    `json:"title,omitempty"`
}

func recordQueryRevisionFingerprint(scope string, configRevision int64, viewRevision string) string {
	raw := scope + ":" + strconv.FormatInt(configRevision, 10) + ":" + viewRevision
	return recordQueryChecksum([]byte(raw))
}

func (position recordQueryPosition) fingerprint(scope string) string {
	scope = recordQueryRevisionFingerprint(scope, position.ConfigRevision, position.ViewRevision)
	if position.BusinessLineDirectoryRevision != nil {
		scope = recordQueryChecksum([]byte(scope + ":" + strconv.FormatInt(*position.BusinessLineDirectoryRevision, 10)))
	}
	return scope
}

func encodeRecordCandidateCursor(scope string, configRevision int64, id string, createdAt time.Time) (string, error) {
	position := recordQueryPosition{
		Version: 1, ConfigRevision: configRevision, ID: id, At: &createdAt,
	}
	position.Scope = position.fingerprint(scope)
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordCandidateCursor(cursor, scope string, configRevision int64) (recordQueryPosition, error) {
	if cursor == "" {
		return recordQueryPosition{}, nil
	}
	badCursor := invalid("invalid_cursor", "工作项查询分页标识无效或不属于此查询")
	if len(cursor) > 4096 {
		return recordQueryPosition{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || !utf8.Valid(raw) {
		return recordQueryPosition{}, badCursor
	}
	var position recordQueryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Version != 1 ||
		!ValidWorkItemID(position.ID) || position.ConfigRevision < 0 || position.ViewRevision != "" ||
		position.BusinessLineDirectoryRevision != nil ||
		position.Scope != position.fingerprint(scope) ||
		position.At == nil || position.Title != nil || position.At.IsZero() {
		return recordQueryPosition{}, badCursor
	}
	if position.ConfigRevision != configRevision {
		return recordQueryPosition{}, conflict("stale_query_cursor", "项目配置或保存视图已更新，从查询首屏重新加载")
	}
	return position, nil
}
