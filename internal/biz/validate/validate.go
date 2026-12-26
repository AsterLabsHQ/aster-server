package validate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/big"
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

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// ConfigIdentifierPattern matches canonical configuration and resource identifiers.
var ConfigIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// RecordDisplayCodePattern also describes the published event field.
var RecordDisplayCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,11}-[1-9][0-9]{0,18}$`)

// ParseRecordDisplayCode bounds the numeric suffix to the database column.
func ParseRecordDisplayCode(code string) (prefix string, number int64, ok bool) {
	if !RecordDisplayCodePattern.MatchString(code) {
		return "", 0, false
	}
	prefix, digits, _ := strings.Cut(code, "-")
	number, err := strconv.ParseInt(digits, 10, 64)
	return prefix, number, err == nil
}

// ConfigIdentifier reports whether id matches the canonical configuration identifier format.
func ConfigIdentifier(id string) bool {
	return ConfigIdentifierPattern.MatchString(id)
}

// ValidDefinitionIDs reports whether ids has at most limit unique valid configuration identifiers.
func ValidDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ConfigIdentifierPattern.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// ValidRequiredDate reports whether value is a non-empty canonical YYYY-MM-DD date with Year() > 0.
func ValidRequiredDate(value string) bool {
	if len(value) != len(time.DateOnly) {
		return false
	}
	parsed, err := time.Parse(time.DateOnly, value)
	return err == nil && parsed.Year() > 0 && parsed.Format(time.DateOnly) == value
}

// ValidScheduleDate reports whether value is empty or a valid canonical YYYY-MM-DD date with Year() > 0.
func ValidScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	return ValidRequiredDate(value)
}

// ConfigText validates a non-blank UTF-8 text label within maxRunes containing no NUL bytes.
func ConfigText(text string, maxRunes int) bool {
	return strings.TrimSpace(text) != "" && !strings.ContainsRune(text, 0) && utf8.RuneCountInString(text) <= maxRunes
}

// StrictConfigText validates a non-blank UTF-8 text label within maxRunes with no control or line-separator characters.
func StrictConfigText(text string, maxRunes int) bool {
	return strings.TrimSpace(text) != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= maxRunes &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

// FilterText validates a non-empty raw filter string within maxRunes containing valid UTF-8 and no NUL bytes.
func FilterText(text string, maxRunes int) bool {
	return text != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= maxRunes && !strings.ContainsRune(text, 0)
}

// IndexBy builds a lookup map from items keyed by key(item).
func IndexBy[T any](items []T, key func(T) string) map[string]T {
	indexed := make(map[string]T, len(items))
	for _, item := range items {
		indexed[key(item)] = item
	}
	return indexed
}

// SliceOrEmpty returns an empty non-nil slice when items is nil.
func SliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

// ValidFieldJSON checks UTF-8, JSON validity, and surrogate escape safety for PostgreSQL JSONB.
func ValidFieldJSON(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && ValidFieldJSONEscapes(raw)
}

// ValidFieldJSONEscapes rejects lone UTF-16 surrogates that PostgreSQL JSONB rejects.
func ValidFieldJSONEscapes(raw []byte) bool {
	for {
		index := bytes.IndexByte(raw, '\\')
		if index < 0 {
			return true
		}
		raw = raw[index+1:]
		if len(raw) == 0 {
			return false
		}
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		if len(raw) < 5 {
			return false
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

// ValidTagLabel checks one tag string.
func ValidTagLabel(value string) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= 64 &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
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
		if *dest != "" || decoder.Decode(dest) != nil || !ValidRequiredDate(*dest) {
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

// NormalizeCanonicalJSONNumber canonicalizes a valid JSON number into scientific notation
// without trailing zeros (or "0" for zero).
func NormalizeCanonicalJSONNumber(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty number")
	}
	text := raw
	negative := false
	if text[0] == '-' {
		negative = true
		text = text[1:]
	}
	mantissa, expPart, hasExp := strings.Cut(text, "e")
	if !hasExp {
		mantissa, expPart, hasExp = strings.Cut(text, "E")
	}
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if intPart == "" || (hasDot && fracPart == "") {
		return "", errors.New("invalid mantissa")
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return "", errors.New("leading zero")
	}
	for i := 0; i < len(intPart); i++ {
		if intPart[i] < '0' || intPart[i] > '9' {
			return "", errors.New("invalid digit")
		}
	}
	for i := 0; i < len(fracPart); i++ {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return "", errors.New("invalid fraction digit")
		}
	}
	exp := 0
	if hasExp {
		if expPart == "" {
			return "", errors.New("empty exponent")
		}
		parsed, err := strconv.Atoi(expPart)
		if err != nil {
			return "", err
		}
		exp = parsed
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return "0", nil
	}
	exp -= len(fracPart)
	trimmed := strings.TrimRight(digits, "0")
	exp += len(digits) - len(trimmed)
	digits = trimmed
	prefix := ""
	if negative {
		prefix = "-"
	}
	if exp == 0 {
		return prefix + digits, nil
	}
	return prefix + digits + "e" + strconv.Itoa(exp), nil
}

// NormalizeRecordFilterNumber parses and normalizes a numeric filter operand into canonical JSON form.
func NormalizeRecordFilterNumber(raw json.RawMessage, percentage bool) (string, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" || !ValidFieldJSON(raw) {
		return "", errs.Invalid("invalid_record_filter", "数字筛选值无效")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", errs.Invalid("invalid_record_filter", "数字筛选值无效")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", errs.Invalid("invalid_record_filter", "数字筛选值无效")
	}
	number, ok := value.(json.Number)
	if !ok || !ValidFieldDecimal(number, percentage) {
		return "", errs.Invalid("invalid_record_filter", "数字筛选值超出范围或格式无效")
	}
	normalized, err := NormalizeCanonicalJSONNumber(string(number))
	if err != nil {
		return "", errs.Invalid("invalid_record_filter", "数字筛选值无效")
	}
	return normalized, nil
}

// NormalizeFilterNumberRaw normalizes a JSON numeric token string for filter comparison
// with PostgreSQL numeric precision bounds (max 131072 integer digits, max 16383 fractional digits).
func NormalizeFilterNumberRaw(number string) (json.RawMessage, error) {
	var exponent int64
	if i := strings.IndexAny(number, "eE"); i != -1 {
		var err error
		exponent, err = strconv.ParseInt(number[i+1:], 10, 32)
		if err != nil {
			return nil, errs.Invalid("invalid_record_filter", "筛选数字超出支持范围")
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
		return nil, errs.Invalid("invalid_record_filter", "筛选数字超出支持范围")
	}
	if exponent == 0 {
		return json.RawMessage(sign + significant), nil
	}
	return json.RawMessage(sign + significant + "e" + strconv.FormatInt(exponent, 10)), nil
}

// JSONValuesEqual compares two JSON values semantically (ignoring formatting,
// object key order, and numeric representation differences such as 1 vs 1.0).
func JSONValuesEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	va, okA := decodeCanonicalJSON(a)
	vb, okB := decodeCanonicalJSON(b)
	if !okA || !okB {
		return false
	}
	return jsonCanonicalEqual(va, vb)
}

func decodeCanonicalJSON(raw json.RawMessage) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return val, true
}

func jsonCanonicalEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch va := a.(type) {
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case json.Number:
		vb, ok := b.(json.Number)
		if !ok {
			return false
		}
		if va == vb {
			return true
		}
		ra, okA := new(big.Rat).SetString(string(va))
		rb, okB := new(big.Rat).SetString(string(vb))
		return okA && okB && ra.Cmp(rb) == 0
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !jsonCanonicalEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for k, elemA := range va {
			elemB, exists := vb[k]
			if !exists || !jsonCanonicalEqual(elemA, elemB) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// ChangedRecordFields returns sorted field IDs whose semantic JSON values differ between before and after.
func ChangedRecordFields(before, after map[string]json.RawMessage) []string {
	changed := []string{}
	for id, value := range before {
		if !JSONValuesEqual(value, after[id]) {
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
