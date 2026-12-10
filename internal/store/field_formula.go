package store

import (
	"encoding/json"

	"ones.local/backend/internal/formulakit"
)

const formulaFieldKind = formulakit.FieldKind

var formulaNumberPattern = formulakit.NumberPattern

type (
	formulaRollupRef = formulakit.RollupRef
	formulaValue     = formulakit.Value
)

func isFormulaResultKind(kind string) bool { return formulakit.IsResultKind(kind) }

func cloneFieldFormulaWithReferences(definition *FormulaDefinition, rewriteField, rewriteRollup func(string) string) *FormulaDefinition {
	return formulakit.CloneWithReferences(definition, rewriteField, rewriteRollup)
}

func readOnlyFormula() error { return formulakit.ReadOnlyFormula() }

func normalizeFieldFormula(field Field) error { return formulakit.NormalizeField(field) }

func walkFormulaFields(node FormulaExpression, visit func(string) bool) bool {
	return formulakit.WalkFields(node, visit)
}

func walkFormulaRollups(node FormulaExpression, visit func(formulaRollupRef) bool) bool {
	return formulakit.WalkRollups(node, visit)
}

func validateFormulaFields(fields []Field, visit func(Field, error) bool) {
	formulakit.ValidateFields(fields, visit)
}

func validateFormulaFieldsWithRollups(fields []Field, rollups map[string]ProjectRollup, typeID string, visit func(Field, error) bool) {
	formulakit.ValidateFieldsWithRollups(fields, rollups, typeID, visit)
}

func formulaReadability(fields map[string]Field, canRead func(string) bool) func(string) bool {
	return formulaReadabilityWithRollups(fields, canRead, nil)
}

func formulaReadabilityWithRollups(fields map[string]Field, canRead func(string) bool, canReadRollup func(formulaRollupRef) bool) func(string) bool {
	specs := make(map[string]formulakit.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formulakit.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return formulakit.ReadabilityWithRollups(specs, canRead, canReadRollup)
}

func decodeFormulaValue(kind string, raw json.RawMessage) formulaValue {
	return formulakit.DecodeValue(kind, raw)
}

func evaluateFormulaFields(fields []Field, authorizedValues map[string]json.RawMessage, canRead func(string) bool) map[string]json.RawMessage {
	return formulakit.EvaluateFields(formulakit.SpecsFromFields(fields), authorizedValues, canRead)
}

func evaluateFormulaFieldsWithRollups(fields []Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]json.RawMessage {
	return formulakit.EvaluateFieldsWithRollups(formulakit.SpecsFromFields(fields), values, canRead, rollups)
}

func evaluateFormulaFieldValues(fields []Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]formulaValue {
	return formulakit.EvaluateFieldValues(formulakit.SpecsFromFields(fields), values, canRead, rollups)
}

func encodeFormulaValue(value formulaValue, quoteNumber bool) json.RawMessage {
	return formulakit.EncodeValue(value, quoteNumber)
}
