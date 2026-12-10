package workitem

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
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
	return validate.NormalizeFilterNumberRaw(number)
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

func validFieldJSON(raw []byte) bool { return validate.ValidFieldJSON(raw) }

func validTagLabel(value string) bool { return validate.ValidTagLabel(value) }

func parseTagList(raw json.RawMessage) ([]string, error) { return workitemkit.ParseTagList(raw) }

func choiceFieldOptions(field configmodel.Field, value json.RawMessage) []string {
	return workitemkit.ChoiceFieldOptions(field, value)
}

func parseFieldIDList(raw json.RawMessage) ([]string, error) {
	return workitemkit.ParseFieldIDList(raw)
}

type fieldDateRange = validate.FieldDateRange

func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, error) {
	return validate.ParseFieldDateRange(raw)
}

func validFieldDecimal(value json.Number, percentage bool) bool {
	return validate.ValidFieldDecimal(value, percentage)
}

func validFieldURL(value string) bool { return validate.ValidFieldURL(value) }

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
