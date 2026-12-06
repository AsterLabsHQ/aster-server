package identity

import (
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/platform/errs"
)

func configText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func missing(code, message string) error { return errs.Concealed(code, message) }
