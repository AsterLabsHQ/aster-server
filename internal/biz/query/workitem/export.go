package workitem

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// ImportableOptionPaths keeps paths that resolve back to a single option.
func ImportableOptionPaths(labels, paths map[string]string) map[string]string {
	counts := make(map[string]int, len(labels))
	for id, label := range labels {
		if label != "" {
			counts[label]++
		}
		if path := paths[id]; path != "" && path != label {
			counts[path]++
		}
	}
	out := make(map[string]string, len(paths))
	for id, path := range paths {
		if _, exists := labels[path]; counts[path] == 1 && (!exists || path == id) {
			out[id] = path
		}
	}
	return out
}

// ImportableFieldText also lets an update recognize unchanged, lossy cells.
func ImportableFieldText(raw json.RawMessage, kind string, paths map[string]string, csv bool) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	switch kind {
	case "multi_select", "multi_member", "tags":
		var items []string
		if json.Unmarshal(raw, &items) == nil {
			if kind == "multi_select" {
				for i, id := range items {
					if path := paths[id]; path != "" && !strings.ContainsRune(path, '|') {
						items[i] = path
					}
				}
			}
			return ExportText(strings.Join(items, "|"), csv)
		}
	case "date_range":
		var dr validate.FieldDateRange
		if json.Unmarshal(raw, &dr) == nil && dr.StartDate != "" && dr.EndDate != "" {
			return dr.StartDate + " ~ " + dr.EndDate
		}
	case "number", "percentage":
		return string(raw)
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if path := paths[text]; kind == "select" && path != "" {
				text = path
			}
			return ExportText(text, csv)
		}
	}
	return string(raw)
}

func ImportableScheduleText(start, due string) string {
	if start == "" && due == "" {
		return ""
	}
	return strings.TrimSpace(start + " ~ " + due)
}

// ExportText protects formula-like CSV cells without altering XLSX strings.
func ExportText(value string, csv bool) string {
	if !csv {
		return value
	}
	trimmed := strings.TrimLeftFunc(value, func(char rune) bool {
		return unicode.Is(unicode.Cf, char) || unicode.IsSpace(char) && char != '\t' && char != '\r' && char != '\n'
	})
	first, _ := utf8.DecodeRuneInString(trimmed)
	switch first {
	case '=', '+', '-', '@', '＝', '＋', '－', '＠', '\t', '\r', '\n':
		return "'" + value
	default:
		return value
	}
}
