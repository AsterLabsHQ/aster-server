package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/formulakit"
	"ones.local/backend/internal/platform/validate"
)

const formulaRollupProjectionPageSize = 100

type formulaRollupRef = formulakit.RollupRef
type formulaValue = formulakit.Value

func formulaReadability(fields map[string]configmodel.Field, canRead func(string) bool) func(string) bool {
	specs := make(map[string]formulakit.FieldSpec, len(fields))
	for id, field := range fields {
		specs[id] = formulakit.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return formulakit.Readability(specs, canRead)
}

type recordFormulaAccess struct {
	byType  map[string][]configmodel.Field
	rollups map[string]configmodel.ProjectRollup
}

const formulaFieldColumns = `f.type_id, f.id, f.kind, f.formula FROM field_defs f`
const typeHasFormulaSQL = `EXISTS (
			SELECT 1 FROM field_defs computed WHERE (computed.tenant_id, computed.project_id, computed.type_id)
				= (f.tenant_id, f.project_id, f.type_id) AND computed.kind = 'formula')`

type formulaFieldRow struct {
	typeID string
	field  configmodel.Field
}

func scanFormulaField(row scanner, prefix ...any) (formulaFieldRow, error) {
	var item formulaFieldRow
	var definition []byte
	if err := row.Scan(append(prefix, &item.typeID, &item.field.ID, &item.field.Kind, &definition)...); err != nil {
		return item, err
	}
	if len(definition) != 0 {
		return item, json.Unmarshal(definition, &item.field.Formula)
	}
	return item, nil
}

// preloadFormulaFields primes the same project-local caches as formulaFields,
// including a non-nil empty map for projects without computed fields.
func preloadFormulaFields(ctx context.Context, tx *sql.Tx, tenantID string, accesses map[string]recordAccess) error {
	projects := make([]string, 0, len(accesses))
	for id, access := range accesses {
		projects = append(projects, id)
		access.formulaAccess.byType = make(map[string][]configmodel.Field)
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.project_id, `+formulaFieldColumns+`
		WHERE f.tenant_id = $1 AND f.project_id = ANY($2::text[]) AND `+typeHasFormulaSQL+`
		ORDER BY f.project_id, f.type_id, f.position`, tenantID, projects)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var projectID string
		item, err := scanFormulaField(rows, &projectID)
		if err != nil {
			return err
		}
		byType := accesses[projectID].formulaAccess.byType
		byType[item.typeID] = append(byType[item.typeID], item.field)
	}
	return rows.Err()
}

func (access recordAccess) formulaFields(ctx context.Context) (map[string][]configmodel.Field, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT `+formulaFieldColumns+`
		WHERE f.tenant_id = $1 AND f.project_id = $2 AND `+typeHasFormulaSQL+` ORDER BY f.type_id, f.position`,
		access.actor.TenantID(), access.projectID)
	fields, err := scanRows(rows, err, func(row scanner) (formulaFieldRow, error) {
		return scanFormulaField(row)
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

func (access recordAccess) projectRecordsFormulaValues(ctx context.Context, records []Record) error {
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
	fieldsByType := make(map[string][]formulakit.FieldSpec)
	for _, row := range rows {
		if _, ok := fieldsByType[row.typeID]; !ok {
			fieldsByType[row.typeID] = formulakit.SpecsFromFields(kinds[row.typeID])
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

func projectFormulaFields(fields []formulakit.FieldSpec, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue) {
	for _, field := range fields {
		if field.Kind == formulakit.FieldKind {
			delete(values, field.ID)
		}
	}
	computed := formulakit.EvaluateFieldsWithRollups(fields, values, canRead, rollups)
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

func (access recordAccess) projectedFormulaRollups(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]formulakit.FieldSpec) (map[string]map[formulaRollupRef]formulaValue, error) {
	targets := make(map[string]map[string][]formulaRollupRef)
	for _, row := range rows {
		if row.archived {
			continue
		}
		for ref := range formulakit.ReadableRollupRefs(kinds[row.typeID], row.canRead, nil) {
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
					value, available := formulakit.DecodeProjectedRollupJSON(definition.Operation, ref, result.value)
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
