package workitemkit

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/errs"
)

const (
	AttachmentFieldKind  = "attachment"
	CompoundFieldKind    = "compound"
	FormulaFieldKind     = "formula"
	MaxRecordAttachments = 20
	MaxCompoundChildren  = 16
	MaxCompoundFieldRows = 50
	MaxRichTextBytes     = 32 * 1024
)

var fieldConfigIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func validFieldDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !fieldConfigIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func validFieldScheduleDate(value string) bool {
	if len(value) != len("2006-01-02") {
		return false
	}
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Year() >= 1 && parsed.Format("2006-01-02") == value
}

func readOnlyFormulaError() error {
	return errs.Invalid("formula_field_read_only", "计算字段为只读字段，由系统自动计算")
}

// InvalidAttachmentReference returns the standard 400 error for unclaimable attachments.
func InvalidAttachmentReference() error {
	return errs.Invalid("invalid_attachment_reference", "附件不可用于此工作项与字段，请重新上传或选择可用附件")
}

// IsMemberField reports whether kind holds member references.
func IsMemberField(kind string) bool { return kind == "member" || kind == "multi_member" }

// RecordValueCleared reports whether value is JSON null.
func RecordValueCleared(value json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

// ConfiguredProjectType looks up typeID in config.Types.
func ConfiguredProjectType(config configmodel.ProjectDefinition, typeID string) (configmodel.ProjectWorkItemType, error) {
	index := slices.IndexFunc(config.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == typeID })
	if index < 0 {
		return configmodel.ProjectWorkItemType{}, errs.Invalid("unknown_type", "请选择项目采用的工作项类型")
	}
	return config.Types[index], nil
}

// ProjectTypeFields resolves all bound fields of kind from config.
func ProjectTypeFields(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) map[string]configmodel.Field {
	fields := make(map[string]configmodel.ProjectField, len(config.Fields))
	for _, field := range config.Fields {
		fields[field.ID] = field
	}
	result := make(map[string]configmodel.Field, len(kind.FieldBindings))
	for _, binding := range kind.FieldBindings {
		result[binding.FieldID] = binding.AsProjectField(fields[binding.FieldID])
	}
	return result
}

// RecordDefaults validates values against kind and fills missing binding defaults.
func RecordDefaults(values map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) (map[string]json.RawMessage, error) {
	return RecordDefaultsWithInputs(values, config, kind, nil)
}

// RecordDefaultsWithInputs validates values against kind, fills missing binding
// defaults, and exempts runtimeInputs from required checks.
func RecordDefaultsWithInputs(values map[string]json.RawMessage, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, runtimeInputs []string) (map[string]json.RawMessage, error) {
	fields := ProjectTypeFields(config, kind)
	result := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		field, exists := fields[id]
		if !exists {
			return nil, errs.Invalid("unknown_field", "字段不属于当前工作项类型")
		}
		if err := ValidateRecordFieldValue(field, value); err != nil {
			return nil, err
		}
		if !RecordValueCleared(value) {
			result[id] = value
		}
	}
	for _, binding := range kind.FieldBindings {
		if _, provided := values[binding.FieldID]; !provided && binding.DefaultValue != nil {
			result[binding.FieldID] = binding.DefaultValue
		}
		if binding.Required && result[binding.FieldID] == nil && !slices.Contains(runtimeInputs, binding.FieldID) {
			return nil, errs.Invalid("required_field", "请填写所有必填字段")
		}
	}
	return result, nil
}

// ValidateRecordFieldValue validates a single field value including null-clear semantics.
func ValidateRecordFieldValue(field configmodel.Field, value json.RawMessage) error {
	if field.Kind == FormulaFieldKind {
		return readOnlyFormulaError()
	}
	if RecordValueCleared(value) {
		if field.Required {
			return errs.Invalid("required_field", "请填写所有必填字段")
		}
		return nil
	}
	return ValidateSnapshotFieldValue(field, value)
}

// ApplyRecordValue sets or deletes id in values according to null-clear semantics.
func ApplyRecordValue(values map[string]json.RawMessage, id string, value json.RawMessage) {
	if RecordValueCleared(value) {
		delete(values, id)
	} else {
		values[id] = value
	}
}

// RecordTransitionBranchValues overlays submission-only values onto values for branch evaluation.
func RecordTransitionBranchValues(values map[string]json.RawMessage, submissionOnly []RecordHistoryChange) map[string]json.RawMessage {
	if len(submissionOnly) == 0 {
		return values
	}
	branchValues := maps.Clone(values)
	for _, change := range submissionOnly {
		ApplyRecordValue(branchValues, change.FieldID, change.After)
	}
	return branchValues
}

// ChangedRecordFields returns sorted field IDs whose JSON bytes differ between before and after.
func ChangedRecordFields(before, after map[string]json.RawMessage) []string {
	changed := []string{}
	for id, value := range before {
		if !bytes.Equal(value, after[id]) {
			changed = append(changed, id)
		}
	}
	for id := range after {
		if _, exists := before[id]; !exists {
			changed = append(changed, id)
		}
	}
	slices.Sort(changed)
	return changed
}

// RecordFormHasRequiredValue reports whether raw satisfies a required form field.
func RecordFormHasRequiredValue(field configmodel.Field, raw json.RawMessage) bool {
	return len(raw) > 0 && !RecordValueCleared(raw) && ValidateRecordFieldValue(field, raw) == nil
}

// ParseAttachmentFieldIDs parses and validates an attachment ID array.
func ParseAttachmentFieldIDs(raw json.RawMessage) ([]string, error) {
	ids, err := ParseFieldIDList(raw)
	if err != nil || len(ids) > MaxRecordAttachments {
		return nil, errs.Invalid("invalid_field_value", "附件字段须为最多 20 个不同附件标识组成的数组")
	}
	return ids, nil
}

// ValidateFieldValue validates raw against field.Kind and returns the selected option for select fields.
func ValidateFieldValue(field configmodel.Field, raw json.RawMessage) (string, error) {
	if field.Kind == FormulaFieldKind {
		return "", readOnlyFormulaError()
	}
	if field.Kind == CompoundFieldKind {
		return "", ValidateCompoundFieldValue(field, raw)
	}
	if field.Kind == AttachmentFieldKind {
		if !ValidFieldJSON(raw) {
			return "", errs.Invalid("invalid_field_value", "附件字段需要有效的附件标识数组")
		}
		ids, err := ParseAttachmentFieldIDs(raw)
		if err == nil && field.Required && len(ids) == 0 {
			err = errs.Invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	if field.Kind == "tags" {
		tags, err := ParseTagList(raw)
		if err == nil && field.Required && len(tags) == 0 {
			err = errs.Invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if !ValidFieldJSON(raw) || decoder.Decode(&value) != nil {
		return "", errs.Invalid("invalid_field_value", "字段值不是有效的 JSON")
	}
	str, isString := value.(string)
	switch field.Kind {
	case "text":
		if !isString || strings.ContainsRune(str, 0) {
			return "", errs.Invalid("invalid_field_value", "文本字段需要文本值")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", errs.Invalid("required_field", "请填写所有必填字段")
		}
	case "rich_text":
		if !isString || len(str) > MaxRichTextBytes || strings.ContainsFunc(str, func(r rune) bool {
			return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
		}) {
			return "", errs.Invalid("invalid_field_value", "Markdown 源文本最多 32768 字节，仅允许换行、回车和制表控制字符")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", errs.Invalid("required_field", "请填写所有必填字段")
		}
	case "number", "percentage":
		number, ok := value.(json.Number)
		if !ok {
			return "", errs.Invalid("invalid_field_value", "数字字段需要数字")
		}
		if !ValidFieldDecimal(number, field.Kind == "percentage") {
			if field.Kind == "percentage" {
				return "", errs.Invalid("invalid_field_value", "百分比须为 0 至 100 的有效数字")
			}
			return "", errs.Invalid("invalid_field_value", "数字超出支持范围")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return "", errs.Invalid("invalid_field_value", "开关字段需要布尔值")
		}
	case "select":
		if !isString || strings.ContainsRune(str, 0) {
			return "", errs.Invalid("invalid_field_value", "选择字段需要选项标识")
		}
		return str, nil
	case "member":
		if !isString || !fieldConfigIdentifier.MatchString(str) {
			return "", errs.Invalid("invalid_field_value", "成员字段需要有效的成员标识")
		}
	case "multi_select", "multi_member":
		ids, err := ParseFieldIDList(raw)
		if err != nil {
			return "", err
		}
		if field.Required && len(ids) == 0 {
			return "", errs.Invalid("required_field", "请填写所有必填字段")
		}
	case "date":
		if !isString || str == "" || !validFieldScheduleDate(str) {
			return "", errs.Invalid("invalid_field_value", "日期字段需要有效的 YYYY-MM-DD 日期")
		}
	case "date_range":
		if _, err := ParseFieldDateRange(raw); err != nil {
			return "", err
		}
	case "url":
		if !isString || !ValidFieldURL(str) {
			return "", errs.Invalid("invalid_field_value", "链接字段需要有效的 HTTP 或 HTTPS 绝对链接")
		}
	default:
		return "", errs.Invalid("invalid_field_kind", "字段类型无效")
	}
	return "", nil
}

// ValidFieldJSON checks UTF-8, JSON validity, and surrogate escape safety for PostgreSQL JSONB.
func ValidFieldJSON(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && ValidFieldJSONEscapes(raw)
}

// ValidTagLabel checks one tag string.
func ValidTagLabel(value string) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= 64 &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

// ParseTagList parses and validates a tags field value.
func ParseTagList(raw json.RawMessage) ([]string, error) {
	badTags := errs.Invalid("invalid_field_value", "标签须为不重复的文本数组，最多 50 个，每个 1 至 64 字且首尾无空白或控制字符")
	var tags []string
	if !ValidFieldJSON(raw) || json.Unmarshal(raw, &tags) != nil || tags == nil || len(tags) > 50 {
		return nil, badTags
	}
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !ValidTagLabel(tag) || seen[tag] {
			return nil, badTags
		}
		seen[tag] = true
	}
	return tags, nil
}

// ValidFieldJSONEscapes rejects lone UTF-16 surrogates that PostgreSQL JSONB rejects.
func ValidFieldJSONEscapes(raw []byte) bool {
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

// ValidateSnapshotFieldValue validates value against field and its inline options.
func ValidateSnapshotFieldValue(field configmodel.Field, value json.RawMessage) error {
	if _, err := ValidateFieldValue(field, value); err != nil {
		return err
	}
	for _, id := range ChoiceFieldOptions(field, value) {
		if !slices.ContainsFunc(field.Options, func(option configmodel.Option) bool { return option.ID == id }) {
			return errs.Invalid("invalid_field_option", "字段选项无效")
		}
	}
	return nil
}

// ChoiceFieldOptions extracts selected option IDs from a select/multi_select value.
func ChoiceFieldOptions(field configmodel.Field, value json.RawMessage) []string {
	return FieldReferenceValues(field, value, "select", "multi_select")
}

// MemberFieldValues extracts referenced member IDs from a member/multi_member value.
func MemberFieldValues(field configmodel.Field, value json.RawMessage) []string {
	return FieldReferenceValues(field, value, "member", "multi_member")
}

// FieldReferenceValues extracts scalar or array string IDs for single/multiple reference kinds.
func FieldReferenceValues(field configmodel.Field, value json.RawMessage, single, multiple string) []string {
	if RecordValueCleared(value) {
		return nil
	}
	switch field.Kind {
	case single:
		var id string
		if json.Unmarshal(value, &id) == nil {
			return []string{id}
		}
	case multiple:
		var ids []string
		if json.Unmarshal(value, &ids) == nil {
			return ids
		}
	}
	return nil
}

// ParseFieldIDList parses a JSON array of up to 100 distinct config identifiers.
func ParseFieldIDList(raw json.RawMessage) ([]string, error) {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || !validFieldDefinitionIDs(ids, 100) {
		return nil, errs.Invalid("invalid_field_value", "多值字段需要由最多 100 个不同标识组成的数组")
	}
	return ids, nil
}

// FieldDateRange is the JSON representation of a date_range field value.
type FieldDateRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

// ParseFieldDateRange parses and validates a date_range JSON object.
func ParseFieldDateRange(raw json.RawMessage) (FieldDateRange, error) {
	var result FieldDateRange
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
		if *dest != "" || decoder.Decode(dest) != nil || *dest == "" || !validFieldScheduleDate(*dest) {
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

// ValidFieldDecimal checks numeric range and PostgreSQL JSONB decimal bounds.
func ValidFieldDecimal(value json.Number, percentage bool) bool {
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

// ValidFieldURL validates an absolute HTTP(S) URL for url fields and help links.
func ValidFieldURL(value string) bool {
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

// ParseCompoundFieldRows parses a compound field's JSON array of non-empty row objects.
func ParseCompoundFieldRows(value json.RawMessage) ([]map[string]json.RawMessage, error) {
	invalidRows := errs.Invalid("invalid_field_value", "复合字段须为最多 50 个非空对象的数组，每行子字段标识不能重复")
	var rows []json.RawMessage
	if !ValidFieldJSON(value) || json.Unmarshal(value, &rows) != nil || rows == nil || len(rows) > MaxCompoundFieldRows {
		return nil, invalidRows
	}
	result := make([]map[string]json.RawMessage, len(rows))
	for i, row := range rows {
		decoder := json.NewDecoder(bytes.NewReader(row))
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return nil, invalidRows
		}
		cells := make(map[string]json.RawMessage)
		for decoder.More() {
			key, err := decoder.Token()
			id, ok := key.(string)
			if err != nil || !ok || cells[id] != nil || len(cells) == MaxCompoundChildren {
				return nil, invalidRows
			}
			var cell json.RawMessage
			if err := decoder.Decode(&cell); err != nil || RecordValueCleared(cell) {
				return nil, errs.Invalid("invalid_field_value", "复合字段单元格不能为空值，可省略可选子字段")
			}
			cells[id] = cell
		}
		if len(cells) == 0 {
			return nil, invalidRows
		}
		result[i] = cells
	}
	return result, nil
}

// ValidateCompoundFieldValue validates a compound field value against its child schema.
func ValidateCompoundFieldValue(field configmodel.Field, value json.RawMessage) error {
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return err
	}
	if field.Required && len(rows) == 0 {
		return errs.Invalid("required_field", "复合必填字段至少需要一行")
	}
	for _, row := range rows {
		known := 0
		for _, child := range field.Children {
			cell, provided := row[child.ID]
			if !provided {
				if child.Required {
					return errs.Invalid("required_field", "复合字段的每一行均须填写全部必填子字段")
				}
				continue
			}
			known++
			if err := ValidateSnapshotFieldValue(child.AsField(), cell); err != nil {
				return err
			}
		}
		if known != len(row) {
			return errs.Invalid("invalid_field_value", "复合字段包含未定义的子字段")
		}
	}
	return nil
}

type compoundMemberReference struct {
	childID  string
	memberID string
}

func compoundFieldMemberCounts(field configmodel.Field, value json.RawMessage) map[compoundMemberReference]int {
	if !slices.ContainsFunc(field.Children, func(child configmodel.CompoundFieldChild) bool { return IsMemberField(child.Kind) }) {
		return nil
	}
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return nil
	}
	var members map[compoundMemberReference]int
	for _, row := range rows {
		for _, child := range field.Children {
			for _, id := range MemberFieldValues(child.AsField(), row[child.ID]) {
				if members == nil {
					members = make(map[compoundMemberReference]int)
				}
				members[compoundMemberReference{childID: child.ID, memberID: id}]++
			}
		}
	}
	return members
}

// CollectNewFieldMembers records member IDs newly added to field between before and after.
func CollectNewFieldMembers(target map[string]struct{}, field configmodel.Field, before, after json.RawMessage) {
	if field.Kind == CompoundFieldKind {
		previous := compoundFieldMemberCounts(field, before)
		for reference, count := range compoundFieldMemberCounts(field, after) {
			if count > previous[reference] {
				target[reference.memberID] = struct{}{}
			}
		}
		return
	}
	newMembers := MemberFieldValues(field, after)
	if len(newMembers) == 0 {
		return
	}
	previousMembers := make(map[string]bool)
	for _, id := range MemberFieldValues(field, before) {
		previousMembers[id] = true
	}
	for _, id := range newMembers {
		if !previousMembers[id] {
			target[id] = struct{}{}
		}
	}
}

// ProjectPinnedCompoundValue strips cells incompatible with a pinned compound field schema.
func ProjectPinnedCompoundValue(pinned, current configmodel.Field, value json.RawMessage) json.RawMessage {
	if pinned.Kind != CompoundFieldKind || current.Kind != CompoundFieldKind {
		return value
	}
	rows, err := ParseCompoundFieldRows(value)
	if err != nil {
		return value
	}
	children := make(map[string]configmodel.CompoundFieldChild, len(pinned.Children))
	for _, child := range pinned.Children {
		children[child.ID] = child
	}
	changed := false
	projectedRows := rows[:0]
	for _, row := range rows {
		for _, child := range current.Children {
			if cell, present := row[child.ID]; present && !pinnedCompoundCellFits(children[child.ID], child, cell) {
				delete(row, child.ID)
				changed = true
			}
		}
		if len(row) > 0 {
			projectedRows = append(projectedRows, row)
		}
	}
	if !changed {
		return value
	}
	projected, _ := json.Marshal(projectedRows)
	return projected
}

// PinnedCompoundWriteWouldReplaceCurrentData reports whether writing a pinned compound submission would clobber incompatible current data.
func PinnedCompoundWriteWouldReplaceCurrentData(pinned, current configmodel.Field, before, submitted json.RawMessage) bool {
	if pinned.Kind != CompoundFieldKind || current.Kind != CompoundFieldKind {
		return false
	}
	pinnedChildren := make(map[string]configmodel.CompoundFieldChild, len(pinned.Children))
	for _, child := range pinned.Children {
		pinnedChildren[child.ID] = child
	}
	currentChildren := make(map[string]configmodel.CompoundFieldChild, len(current.Children))
	for _, child := range current.Children {
		currentChildren[child.ID] = child
	}
	beforeRows, _ := ParseCompoundFieldRows(before)
	for _, row := range beforeRows {
		for id, cell := range row {
			if !pinnedCompoundCellFits(pinnedChildren[id], currentChildren[id], cell) {
				return true
			}
		}
	}
	submittedRows, _ := ParseCompoundFieldRows(submitted)
	for _, row := range submittedRows {
		for id := range row {
			if currentChildren[id].Kind != pinnedChildren[id].Kind {
				return true
			}
		}
	}
	return false
}

func pinnedCompoundCellFits(pinned, current configmodel.CompoundFieldChild, value json.RawMessage) bool {
	return pinned.Kind == current.Kind && pinned.Kind != "" && ValidateSnapshotFieldValue(pinned.AsField(), value) == nil
}

// ApplyRecordTransitionForm validates and merges transition/node form submissions into values.
func ApplyRecordTransitionForm(values map[string]json.RawMessage, currentFields map[string]configmodel.Field, input map[string]json.RawMessage, form *configmodel.RecordTransitionForm, members map[string]struct{}) ([]RecordHistoryChange, error) {
	if form == nil {
		if len(input) != 0 {
			return nil, errs.Invalid("unexpected_transition_values", "当前流转未配置表单")
		}
		return nil, nil
	}
	fields := make(map[string]configmodel.Field, len(form.Fields))
	for _, field := range form.Fields {
		fields[field.ID] = field
	}
	for id := range input {
		if _, exists := fields[id]; !exists {
			return nil, errs.Invalid("unknown_transition_field", "请选择该流转表单中的字段")
		}
	}
	var submissionOnly []RecordHistoryChange
	for _, field := range form.Fields {
		current, bound := currentFields[field.ID]
		var previousMemberValue json.RawMessage
		if bound && current.Kind == field.Kind {
			previousMemberValue = ProjectPinnedCompoundValue(field, current, values[field.ID])
		}
		value, submitted := input[field.ID]
		if !submitted {
			if field.Required {
				value := ProjectPinnedCompoundValue(field, current, values[field.ID])
				if !RecordFormHasRequiredValue(field, value) {
					return nil, errs.Invalid("transition_required_field", "请填写流转表单的必填字段")
				}
				if members != nil {
					CollectNewFieldMembers(members, field, previousMemberValue, value)
				}
			}
			continue
		}
		if err := ValidateRecordFieldValue(field, value); err != nil {
			return nil, err
		}
		if members != nil {
			CollectNewFieldMembers(members, field, previousMemberValue, value)
		}
		if bound && (current.Kind != field.Kind || ValidateRecordFieldValue(current, value) != nil ||
			PinnedCompoundWriteWouldReplaceCurrentData(field, current, values[field.ID], value)) {
			submissionOnly = append(submissionOnly, RecordHistoryChange{Field: "value", FieldID: field.ID, After: value})
			continue
		}
		ApplyRecordValue(values, field.ID, value)
	}
	return submissionOnly, nil
}
