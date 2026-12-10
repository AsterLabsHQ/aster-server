package views

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/formulakit"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

const (
	formulaFieldKind                = formulakit.FieldKind
	attachmentFieldKind             = workitemkit.AttachmentFieldKind
	compoundFieldKind               = workitemkit.CompoundFieldKind
	rollupCount                     = formulakit.RollupCount
	rollupSum                       = formulakit.RollupSum
	rollupStatusCount               = formulakit.RollupStatCnt
	rollupChildrenHop               = "children"
	rollupDescendantsHop            = "descendants"
	rollupForward                   = "forward"
	rollupReverse                   = "reverse"
	formulaRollupProjectionPageSize = 100
)

type (
	formulaDefinition = configmodel.FormulaDefinition
	formulaExpression = configmodel.FormulaExpression
	formulaRollupRef  = formulakit.RollupRef
	formulaValue      = formulakit.Value
)

func fieldSpecs(fields []fieldDef) []formulakit.FieldSpec {
	specs := make([]formulakit.FieldSpec, len(fields))
	for i, field := range fields {
		specs[i] = formulakit.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

func fieldSpecMap(fields map[string]fieldDef) map[string]formulakit.FieldSpec {
	specs := make(map[string]formulakit.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formulakit.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

func isFormulaResultKind(kind string) bool { return formulakit.IsResultKind(kind) }

func walkFormulaFields(node formulaExpression, visit func(string) bool) bool {
	return formulakit.WalkFields(node, visit)
}

func formulaReadability(fields map[string]fieldDef, canRead func(string) bool) func(string) bool {
	return formulakit.Readability(fieldSpecMap(fields), canRead)
}

func formulaReadabilityWithRollups(fields map[string]fieldDef, canRead func(string) bool, canReadRollup func(formulaRollupRef) bool) func(string) bool {
	return formulakit.ReadabilityWithRollups(fieldSpecMap(fields), canRead, canReadRollup)
}

func evaluateFormulaFieldsWithRollups(fields []fieldDef, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]json.RawMessage {
	return formulakit.EvaluateFieldsWithRollups(fieldSpecs(fields), values, canRead, rollups)
}

func evaluateFormulaFieldValues(fields []fieldDef, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]formulaValue {
	return formulakit.EvaluateFieldValues(fieldSpecs(fields), values, canRead, rollups)
}

func encodeFormulaValue(value formulaValue, quoteNumber bool) json.RawMessage {
	return formulakit.EncodeValue(value, quoteNumber)
}

// Formula field catalog & projection.

func (access readAccess) formulaFields(ctx context.Context) (map[string][]fieldDef, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	specsByType, err := authzread.LoadProjectFormulaFields(ctx, access.tx, access.caller.Subject.TenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	byType := make(map[string][]fieldDef, len(specsByType))
	for typeID, specs := range specsByType {
		defs := make([]fieldDef, len(specs))
		for i, spec := range specs {
			defs[i] = fieldDef{ID: spec.ID, Kind: spec.Kind, Formula: spec.Formula}
		}
		byType[typeID] = defs
	}
	if cache != nil {
		cache.byType = byType
	}
	return byType, nil
}

func (access readAccess) formulaRollupDefinitions(ctx context.Context) (map[string]projectRollup, error) {
	cache := access.formulaAccess
	if cache != nil && cache.rollups != nil {
		return cache.rollups, nil
	}
	definitions, err := authzread.LoadProjectRollups(ctx, access.tx, access.caller.Subject.TenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	if cache != nil {
		cache.rollups = definitions
	}
	return definitions, nil
}

type formulaProjectionRow struct {
	id       string
	typeID   string
	values   map[string]json.RawMessage
	readable map[string]bool
}

func (row formulaProjectionRow) canRead(id string) bool {
	return row.readable == nil || row.readable[id]
}

func requestedFormulaFields(fields []fieldDef, requested *[]string) []fieldDef {
	if requested == nil {
		return fields
	}
	selected := formulakit.RequestedFields(fieldSpecs(fields), requested)
	keep := make(map[string]bool, len(selected))
	for _, spec := range selected {
		keep[spec.ID] = true
	}
	out := make([]fieldDef, 0, len(selected))
	for _, field := range fields {
		if keep[field.ID] {
			out = append(out, field)
		}
	}
	return out
}

func (access readAccess) projectQueryFormulas(ctx context.Context, rows []projectedRecordRow, fields map[string][]fieldDef, requested *[]string) error {
	if len(fields) == 0 || len(rows) == 0 {
		return nil
	}
	projection := make([]formulaProjectionRow, 0, len(rows))
	for _, row := range rows {
		if len(fields[row.TypeID]) == 0 {
			continue
		}
		projection = append(projection, queryFormulaProjectionRow(row))
	}
	fieldsByType, rollups, err := access.prepareFormulaRows(ctx, projection, fields, requested)
	if err != nil {
		return err
	}
	for _, row := range projection {
		for _, field := range fieldsByType[row.typeID] {
			if field.Kind == formulaFieldKind {
				delete(row.values, field.ID)
			}
		}
		computed := evaluateFormulaFieldsWithRollups(fieldsByType[row.typeID], row.values, row.canRead, rollups[row.id])
		maps.Copy(row.values, computed)
		if requested != nil {
			maps.DeleteFunc(row.values, func(id string, _ json.RawMessage) bool { return !slices.Contains(*requested, id) })
		}
	}
	return nil
}

func (access readAccess) projectQueryFormulaOperands(ctx context.Context, rows []projectedRecordRow, fields map[string][]fieldDef, requested *[]string) error {
	projection := make([]formulaProjectionRow, len(rows))
	for i, row := range rows {
		projection[i] = queryFormulaProjectionRow(row)
	}
	fieldsByType, rollups, err := access.prepareFormulaRows(ctx, projection, fields, requested)
	if err != nil {
		return err
	}
	for i, row := range projection {
		operands := make(map[string]json.RawMessage)
		for id, value := range evaluateFormulaFieldValues(fieldsByType[row.typeID], row.values, row.canRead, rollups[row.id]) {
			if requested == nil || slices.Contains(*requested, id) {
				operands[id] = encodeFormulaValue(value, false)
			}
		}
		rows[i].Values = operands
	}
	return nil
}

func queryFormulaProjectionRow(row projectedRecordRow) formulaProjectionRow {
	readable := make(map[string]bool, len(row.formulaReadable))
	for _, id := range row.formulaReadable {
		readable[id] = true
	}
	return formulaProjectionRow{id: row.ID, typeID: row.TypeID, values: row.Values, readable: readable}
}

func (access readAccess) prepareFormulaRows(ctx context.Context, rows []formulaProjectionRow, kinds map[string][]fieldDef,
	requested *[]string,
) (map[string][]fieldDef, map[string]map[formulaRollupRef]formulaValue, error) {
	fieldsByType := make(map[string][]fieldDef)
	for _, row := range rows {
		if _, ok := fieldsByType[row.typeID]; !ok {
			fieldsByType[row.typeID] = requestedFormulaFields(kinds[row.typeID], requested)
		}
	}
	rollups, err := access.projectedFormulaRollups(ctx, rows, fieldsByType, requested)
	return fieldsByType, rollups, err
}

func (access readAccess) projectedFormulaRollups(ctx context.Context, rows []formulaProjectionRow, kinds map[string][]fieldDef,
	requested *[]string,
) (map[string]map[formulaRollupRef]formulaValue, error) {
	targets := make(map[string]map[string][]formulaRollupRef)
	for _, row := range rows {
		for ref := range formulakit.ReadableRollupRefs(fieldSpecs(kinds[row.typeID]), row.canRead, requested) {
			if targets[ref.ID] == nil {
				targets[ref.ID] = make(map[string][]formulaRollupRef)
			}
			targets[ref.ID][row.id] = append(targets[ref.ID][row.id], ref)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	definitions, err := access.formulaRollupDefinitions(ctx)
	if err != nil || len(definitions) == 0 {
		return nil, err
	}
	if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}
	scope := authzread.RollupScope{
		TenantID:  access.caller.Subject.TenantID(),
		ProjectID: access.projectID,
		MemberID:  access.memberID(),
		Admin:     access.admin,
	}
	values := make(map[string]map[formulaRollupRef]formulaValue)
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		definition, exists := definitions[id]
		if !exists {
			continue
		}
		byRecord := targets[id]
		for ids := range slices.Chunk(slices.Sorted(maps.Keys(byRecord)), formulaRollupProjectionPageSize) {
			results, err := authzread.CalculateRecordRollups(ctx, access.tx, scope, ids, definition, true)
			if err != nil {
				return nil, err
			}
			for _, result := range results {
				if result.Overflow || result.Withheld {
					continue
				}
				for _, ref := range byRecord[result.ID] {
					value, available := formulakit.DecodeProjectedRollupJSON(definition.Operation, ref, result.Value)
					if available {
						if values[result.ID] == nil {
							values[result.ID] = make(map[formulaRollupRef]formulaValue)
						}
						values[result.ID][ref] = value
					}
				}
			}
		}
	}
	return values, nil
}

// Pure field operand validation helpers delegated to shared packages.

func validFieldJSON(raw []byte) bool { return validate.ValidFieldJSON(raw) }

func validTagLabel(value string) bool { return validate.ValidTagLabel(value) }

func parseFieldDateRange(raw json.RawMessage) (validate.FieldDateRange, error) {
	return validate.ParseFieldDateRange(raw)
}

func validateSnapshotFieldValue(field fieldDef, raw json.RawMessage) error {
	modelField := configmodel.Field{
		ID:       field.ID,
		Kind:     field.Kind,
		Required: field.Required,
		Formula:  field.Formula,
	}
	for _, option := range field.Options {
		modelField.Options = append(modelField.Options, configmodel.Option{ID: option.ID})
	}
	return workitemkit.ValidateSnapshotFieldValue(modelField, raw)
}
