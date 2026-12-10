package identity

import (
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
)

var configIdentifier = validate.ConfigIdentifierPattern

func configText(value string, max int) bool { return validate.ConfigText(value, max) }

func invalid(code, message string) error  { return errs.Invalid(code, message) }
func conflict(code, message string) error { return errs.Conflict(code, message) }
func missing(code, message string) error  { return errs.Concealed(code, message) }

func sliceOrEmpty[T any](items []T) []T { return validate.SliceOrEmpty(items) }

func indexBy[T any](items []T, id func(T) string) map[string]T { return validate.IndexBy(items, id) }

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}
