package workitem

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

const formulaRollupProjectionPageSize = 100

type (
	formulaRollupRef = formulaexpr.RollupRef
	formulaValue     = formulaexpr.Value
)

func formulaReadability(fields map[string]configmodel.Field, canRead func(string) bool) func(string) bool {
	specs := make(map[string]formulaexpr.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formulaexpr.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return formulaexpr.Readability(specs, canRead)
}

type recordFormulaAccess struct {
	byType  map[string][]configmodel.Field
	rollups map[string]configmodel.ProjectRollup
}

func (access recordAccess) formulaFields(ctx context.Context) (map[string][]configmodel.Field, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	type formulaField struct {
		typeID string
		field  configmodel.Field
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT f.type_id, f.id, f.kind, f.formula FROM field_defs f
		WHERE f.tenant_id = $1 AND f.project_id = $2 AND EXISTS (
			SELECT 1 FROM field_defs computed WHERE (computed.tenant_id, computed.project_id, computed.type_id)
				= (f.tenant_id, f.project_id, f.type_id) AND computed.kind = 'formula') ORDER BY f.type_id, f.position`,
		access.actor.TenantID(), access.projectID)
	fields, err := scanRows(rows, err, func(row scanner) (formulaField, error) {
		var item formulaField
		var definition []byte
		if err := row.Scan(&item.typeID, &item.field.ID, &item.field.Kind, &definition); err != nil {
			return item, err
		}
		if len(definition) != 0 {
			return item, json.Unmarshal(definition, &item.field.Formula)
		}
		return item, nil
	})
	if err != nil {
		return nil, err
	}
	byType := make(map[string][]configmodel.Field)
	for _, item := range fields {
		byType[item.typeID] = append(byType[item.typeID], item.field)
	}
	if cache != nil {
		cache.byType = byType
	}
	return byType, nil
}

type recordFormulaProjectionRow struct {
	id       string
	typeID   string
	values   map[string]json.RawMessage
	readable map[string]bool
	archived bool
}

func (row recordFormulaProjectionRow) canRead(id string) bool {
	return fieldReadableByID(row.readable, id)
}

func (access recordAccess) projectRecordsFormulaValues(ctx context.Context, records []workitembiz.Record) error {
	if len(records) == 0 {
		return nil
	}
	kinds, err := access.formulaFields(ctx)
	if err != nil {
		return err
	}
	rows := make([]recordFormulaProjectionRow, 0, len(records))
	for i := range records {
		record := &records[i]
		if len(kinds[record.TypeID]) == 0 {
			record.Values, err = access.projectRecordFieldValues(ctx, *record, record.Values)
			if err != nil {
				return err
			}
			continue
		}
		readable, err := access.readableRecordFieldIDs(ctx, *record)
		if err != nil {
			return err
		}
		values := make(map[string]json.RawMessage, len(record.Values))
		for id, value := range record.Values {
			if fieldReadableByID(readable, id) {
				values[id] = value
			}
		}
		record.Values = values
		rows = append(rows, recordFormulaProjectionRow{
			id: record.ID, typeID: record.TypeID, values: values,
			readable: readable, archived: record.ArchivedAt != nil,
		})
	}
	return access.projectFormulaRows(ctx, rows, kinds)
}

func (access recordAccess) projectFormulaRows(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]configmodel.Field) error {
	if len(rows) == 0 {
		return nil
	}
	fieldsByType := make(map[string][]formulaexpr.FieldSpec)
	for _, row := range rows {
		if _, ok := fieldsByType[row.typeID]; !ok {
			fieldsByType[row.typeID] = formulaexpr.SpecsFromFields(kinds[row.typeID])
		}
	}
	rollups, err := access.projectedFormulaRollups(ctx, rows, fieldsByType)
	if err != nil {
		return err
	}
	for _, row := range rows {
		projectFormulaFields(fieldsByType[row.typeID], row.values, row.canRead, rollups[row.id])
	}
	return nil
}

func projectFormulaFields(fields []formulaexpr.FieldSpec, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue) {
	for _, field := range fields {
		if field.Kind == formulaexpr.FieldKind {
			delete(values, field.ID)
		}
	}
	computed := formulaexpr.EvaluateFieldsWithRollups(fields, values, canRead, rollups)
	maps.Copy(values, computed)
}

func (access recordAccess) formulaRollupDefinitions(ctx context.Context) (map[string]configmodel.ProjectRollup, error) {
	cache := access.formulaAccess
	if cache != nil && cache.rollups != nil {
		return cache.rollups, nil
	}
	var revision int64
	if err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects WHERE (tenant_id,id) = ($1,$2)`,
		access.actor.TenantID(), access.projectID).Scan(&revision); err != nil {
		return nil, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return nil, err
	}
	definitions := validate.IndexBy(definition.Rollups, func(rollup configmodel.ProjectRollup) string { return rollup.ID })
	if cache != nil {
		cache.rollups = definitions
	}
	return definitions, nil
}

func (access recordAccess) projectedFormulaRollups(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]formulaexpr.FieldSpec) (map[string]map[formulaRollupRef]formulaValue, error) {
	targets := make(map[string]map[string][]formulaRollupRef)
	for _, row := range rows {
		if row.archived {
			continue
		}
		for ref := range formulaexpr.ReadableRollupRefs(kinds[row.typeID], row.canRead, nil) {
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
	values := make(map[string]map[formulaRollupRef]formulaValue)
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		definition, exists := definitions[id]
		if !exists {
			continue
		}
		byRecord := targets[id]
		for ids := range slices.Chunk(slices.Sorted(maps.Keys(byRecord)), formulaRollupProjectionPageSize) {
			results, err := calculateRecordRollups(ctx, access, ids, definition, true)
			if err != nil {
				return nil, err
			}
			for _, result := range results {
				if result.overflow || result.withheld {
					continue
				}
				for _, ref := range byRecord[result.id] {
					value, available := formulaexpr.DecodeProjectedRollupJSON(definition.Operation, ref, result.value)
					if available {
						if values[result.id] == nil {
							values[result.id] = make(map[formulaRollupRef]formulaValue)
						}
						values[result.id][ref] = value
					}
				}
			}
		}
	}
	return values, nil
}
