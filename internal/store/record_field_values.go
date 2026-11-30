package store

import (
	"bytes"
	"encoding/json"
	"io"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

func isMemberField(kind string) bool { return kind == "member" || kind == "multi_member" }

const maxRichTextBytes = 32 * 1024

func validateFieldValue(field Field, raw json.RawMessage) (string, error) {
	if field.Kind == formulaFieldKind {
		return "", readOnlyFormula()
	}
	if field.Kind == compoundFieldKind {
		return "", validateCompoundFieldValue(field, raw)
	}
	if field.Kind == attachmentFieldKind {
		if !validFieldJSON(raw) {
			return "", invalid("invalid_field_value", "附件字段需要有效的附件标识数组")
		}
		ids, err := parseAttachmentFieldIDs(raw)
		if err == nil && field.Required && len(ids) == 0 {
			err = invalid("required_field", "请填写所有必填字段")
		}
		return "", err
	}
	if field.Kind == "tags" {
		tags, err := parseTagList(raw)
		if err == nil && field.Required && len(tags) == 0 {
			err = invalid("required_field", "请填写所有必填字段")
		}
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
		if field.Required && strings.TrimSpace(str) == "" {
			return "", invalid("required_field", "请填写所有必填字段")
		}
	case "rich_text":
		if !isString || len(str) > maxRichTextBytes || strings.ContainsFunc(str, func(r rune) bool {
			return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
		}) {
			return "", invalid("invalid_field_value", "Markdown 源文本最多 32768 字节，仅允许换行、回车和制表控制字符")
		}
		if field.Required && strings.TrimSpace(str) == "" {
			return "", invalid("required_field", "请填写所有必填字段")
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
		ids, err := parseFieldIDList(raw)
		if err != nil {
			return "", err
		}
		if field.Required && len(ids) == 0 {
			return "", invalid("required_field", "请填写所有必填字段")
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

// For valid JSON, only strings can contain backslashes. PostgreSQL JSONB rejects
// lone UTF-16 surrogates that encoding/json would silently replace with U+FFFD.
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

func validateSnapshotFieldValue(field Field, value json.RawMessage) error {
	if _, err := validateFieldValue(field, value); err != nil {
		return err
	}
	for _, id := range choiceFieldOptions(field, value) {
		if !slices.ContainsFunc(field.Options, func(option Option) bool { return option.ID == id }) {
			return invalid("invalid_field_option", "字段选项无效")
		}
	}
	return nil
}

func choiceFieldOptions(field Field, value json.RawMessage) []string {
	return fieldReferenceValues(field, value, "select", "multi_select")
}

func memberFieldValues(field Field, value json.RawMessage) []string {
	return fieldReferenceValues(field, value, "member", "multi_member")
}

func fieldReferenceValues(field Field, value json.RawMessage, single, multiple string) []string {
	// Callers validate the shape before extracting references. A cleared value has none.
	if recordValueCleared(value) {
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
		// Preserve the existing numeric field range while rejecting values JSONB cannot store.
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
