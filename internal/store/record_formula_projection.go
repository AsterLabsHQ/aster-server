package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
)

const formulaRollupProjectionPageSize = 100

// A request caches its current formula catalog, even when it projects several
// pages or several records in the same transaction.
type recordFormulaAccess struct {
	byType  map[string][]Field
	rollups map[string]SpaceRollup
}

func redactFieldFormulaExpressions(fields []Field) []Field {
	if !slices.ContainsFunc(fields, func(field Field) bool { return field.Formula != nil }) {
		return fields
	}
	fields = slices.Clone(fields)
	for i := range fields {
		fields[i].Formula = nil
	}
	return fields
}

func (access recordAccess) formulaFields(ctx context.Context) (map[string][]Field, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	type formulaField struct {
		typeID string
		field  Field
	}
	fields, err := queryRows(ctx, access.tx, func(row scanner) (formulaField, error) {
		var item formulaField
		var definition []byte
		if err := row.Scan(&item.typeID, &item.field.ID, &item.field.Kind, &definition); err != nil {
			return item, err
		}
		if len(definition) != 0 {
			return item, json.Unmarshal(definition, &item.field.Formula)
		}
		return item, nil
	}, `SELECT f.type_id, f.id, f.kind, f.formula FROM field_defs f
		WHERE f.tenant_id = $1 AND f.project_id = $2 AND EXISTS (
			SELECT 1 FROM field_defs computed WHERE (computed.tenant_id, computed.project_id, computed.type_id)
				= (f.tenant_id, f.project_id, f.type_id) AND computed.kind = 'formula') ORDER BY f.type_id, f.position`,
		access.actor.TenantID, access.projectID)
	if err != nil {
		return nil, err
	}
	byType := make(map[string][]Field)
	for _, item := range fields {
		byType[item.typeID] = append(byType[item.typeID], item.field)
	}
	if cache != nil {
		cache.byType = byType
	}
	return byType, nil
}

func fieldReadableByID(readable map[string]bool, id string) bool {
	return readable == nil || readable[id]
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
			record.Values, err = access.projectFieldValues(ctx, *record, record.Values)
			if err != nil {
				return err
			}
			continue
		}
		readable, err := access.readableFieldIDs(ctx, *record)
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
		rows = append(rows, recordFormulaProjectionRow{id: record.ID, typeID: record.TypeID, values: values,
			readable: readable, archived: record.ArchivedAt != nil})
	}
	return access.projectFormulaRows(ctx, rows, kinds, nil, false)
}

func projectFormulaFields(fields []Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue, csv bool) {
	for _, field := range fields {
		if field.Kind == formulaFieldKind {
			delete(values, field.ID)
		}
	}
	computed := evaluateFormulaFieldsWithRollups(fields, values, canRead, rollups)
	if csv {
		for _, field := range fields {
			if field.Formula != nil && field.Formula.ResultKind == "number" {
				var exact string
				if value := computed[field.ID]; len(value) != 0 && json.Unmarshal(value, &exact) == nil && formulaNumberPattern.MatchString(exact) {
					computed[field.ID] = json.RawMessage(exact)
				}
			}
		}
	}
	maps.Copy(values, computed)
}

func (query *recordQueryStatement) prepareFormulaProjection(ctx context.Context, access recordAccess, requested *[]string) (map[string][]Field, error) {
	if requested != nil && len(*requested) == 0 {
		return nil, nil
	}
	kinds, err := access.formulaFields(ctx)
	if err != nil {
		return nil, err
	}
	eligible := make(map[string][]Field)
	for id, fields := range kinds {
		if requested == nil || slices.ContainsFunc(fields, func(field Field) bool {
			return field.Kind == formulaFieldKind && slices.Contains(*requested, field.ID)
		}) {
			eligible[id] = fields
			query.formulaTypeIDs = append(query.formulaTypeIDs, id)
		}
	}
	slices.Sort(query.formulaTypeIDs)
	return eligible, nil
}

func (access recordAccess) projectRecordQueryFormulas(ctx context.Context, rows []recordQueryRow, fields map[string][]Field,
	requested *[]string, csv bool) error {
	if len(fields) == 0 || len(rows) == 0 {
		return nil
	}
	projection := make([]recordFormulaProjectionRow, 0, len(rows))
	for _, row := range rows {
		if len(fields[row.TypeID]) == 0 {
			continue
		}
		projection = append(projection, queryFormulaProjectionRow(row))
	}
	return access.projectFormulaRows(ctx, projection, fields, requested, csv)
}

func queryFormulaProjectionRow(row recordQueryRow) recordFormulaProjectionRow {
	readable := make(map[string]bool, len(row.formulaReadable))
	for _, id := range row.formulaReadable {
		readable[id] = true
	}
	return recordFormulaProjectionRow{id: row.ID, typeID: row.TypeID, values: row.Values, readable: readable}
}

func (access recordAccess) projectRecordQueryFormulaOperands(ctx context.Context, rows []recordQueryRow, fields map[string][]Field,
	requested *[]string,
) error {
	projection := make([]recordFormulaProjectionRow, len(rows))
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

func (access recordAccess) projectFormulaRows(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]Field,
	requested *[]string, csv bool) error {
	fieldsByType, rollups, err := access.prepareFormulaRows(ctx, rows, kinds, requested)
	if err != nil {
		return err
	}
	for _, row := range rows {
		projectFormulaFields(fieldsByType[row.typeID], row.values, row.canRead, rollups[row.id], csv)
		if requested != nil {
			maps.DeleteFunc(row.values, func(id string, _ json.RawMessage) bool { return !slices.Contains(*requested, id) })
		}
	}
	return nil
}

func (access recordAccess) prepareFormulaRows(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]Field,
	requested *[]string,
) (map[string][]Field, map[string]map[formulaRollupRef]formulaValue, error) {
	fieldsByType := make(map[string][]Field)
	for _, row := range rows {
		if _, ok := fieldsByType[row.typeID]; !ok {
			fieldsByType[row.typeID] = requestedFormulaFields(kinds[row.typeID], requested)
		}
	}
	rollups, err := access.projectedFormulaRollups(ctx, rows, fieldsByType, requested)
	return fieldsByType, rollups, err
}

func requestedFormulaFields(fields []Field, requested *[]string) []Field {
	if requested == nil {
		return fields
	}
	byID := indexBy(fields, func(field Field) string { return field.ID })
	needed := make(map[string]bool)
	var include func(string) bool
	include = func(id string) bool {
		field := byID[id]
		if field.Formula != nil && !needed[id] {
			needed[id] = true
			walkFormulaFields(field.Formula.Expression, include)
		}
		return true
	}
	for _, id := range *requested {
		include(id)
	}
	return slices.DeleteFunc(slices.Clone(fields), func(field Field) bool { return field.Kind == formulaFieldKind && !needed[field.ID] })
}

func readableFormulaRollupRefs(fields []Field, requested *[]string, canRead func(string) bool) map[formulaRollupRef]bool {
	byID := indexBy(fields, func(field Field) string { return field.ID })
	readable := formulaReadability(byID, canRead)
	visited := make(map[string]bool)
	refs := make(map[formulaRollupRef]bool)
	var collect func(string) bool
	collect = func(id string) bool {
		field := byID[id]
		if field.Formula == nil || visited[id] {
			return true
		}
		visited[id] = true
		walkFormulaRollups(field.Formula.Expression, func(ref formulaRollupRef) bool {
			refs[ref] = true
			return true
		})
		walkFormulaFields(field.Formula.Expression, collect)
		return true
	}
	for _, field := range fields {
		if field.Formula != nil && (requested == nil || slices.Contains(*requested, field.ID)) && readable(field.ID) {
			collect(field.ID)
		}
	}
	return refs
}

func (access recordAccess) formulaRollupDefinitions(ctx context.Context) (map[string]SpaceRollup, error) {
	cache := access.formulaAccess
	if cache != nil && cache.rollups != nil {
		return cache.rollups, nil
	}
	var revision int64
	if err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects WHERE (tenant_id,id) = ($1,$2)`,
		access.actor.TenantID, access.projectID).Scan(&revision); err != nil {
		return nil, err
	}
	release, err := loadAdoptedSpaceRelease(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil {
		return nil, err
	}
	definitions := make(map[string]SpaceRollup)
	if release != nil {
		definitions = indexBy(release.Configuration.Rollups, func(rollup SpaceRollup) string { return rollup.ID })
	}
	if cache != nil {
		cache.rollups = definitions
	}
	return definitions, nil
}

func (access recordAccess) projectedFormulaRollups(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]Field,
	requested *[]string) (map[string]map[formulaRollupRef]formulaValue, error) {
	targets := make(map[string]map[string][]formulaRollupRef)
	for _, row := range rows {
		if row.archived {
			continue
		}
		for ref := range readableFormulaRollupRefs(kinds[row.typeID], requested, row.canRead) {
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
					value, available := decodeProjectedRollupValue(definition.Operation, ref, result.value)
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

func decodeProjectedRollupValue(operation string, ref formulaRollupRef, raw json.RawMessage) (formulaValue, bool) {
	if operation == rollupStatusCount {
		var counts map[string]json.RawMessage
		if err := json.Unmarshal(raw, &counts); err != nil {
			return formulaValue{}, false
		}
		category := ref.StatusCategory
		if category == "in_progress" {
			category = "inProgress"
		}
		raw = counts[category]
	} else if ref.StatusCategory != "" {
		return formulaValue{}, false
	}
	if operation == rollupSum && string(raw) == "null" {
		return formulaValue{}, true
	}
	value := decodeFormulaValue("number", raw)
	return value, value.kind == "number"
}
