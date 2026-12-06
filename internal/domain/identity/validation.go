package identity

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/platform/errs"
)

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func configText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func invalid(code, message string) error  { return errs.Invalid(code, message) }
func conflict(code, message string) error { return errs.Conflict(code, message) }
func missing(code, message string) error  { return errs.Concealed(code, message) }

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func indexBy[T any](items []T, id func(T) string) map[string]T {
	result := make(map[string]T, len(items))
	for _, item := range items {
		result[id(item)] = item
	}
	return result
}

func validDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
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
