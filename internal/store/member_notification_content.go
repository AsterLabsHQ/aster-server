package store

import "context"

type notificationRecordReference struct {
	projectID string
	recordID  string
}

type notificationProjectFields struct {
	admin     bool
	byType    map[string][]Field
	records   map[string]*recordFormulaProjectionRow
	requested map[string]bool
}

func (project notificationProjectFields) render(ctx context.Context, access recordAccess) (map[string]map[string]string, error) {
	var requested []string
	for id := range project.requested {
		requested = append(requested, id)
	}
	rows := make([]recordFormulaProjectionRow, 0, len(project.records))
	for _, record := range project.records {
		rows = append(rows, *record)
	}
	// Reuse record projection's related-record rollup checks. For ordinary
	// fields, this makes no further database calls.
	formulaFields, rollups, err := access.prepareFormulaRows(ctx, rows, project.byType, &requested)
	if err != nil {
		return nil, err
	}
	result := make(map[string]map[string]string, len(rows))
	for _, row := range rows {
		fields := make(map[string]string, len(requested))
		for id, raw := range row.values {
			if project.requested[id] {
				fields[id] = notificationFieldText(raw)
			}
		}
		for _, field := range formulaFields[row.typeID] {
			if field.Formula != nil {
				delete(fields, field.ID)
			}
		}
		for id, value := range evaluateFormulaFieldValues(formulaFields[row.typeID], row.values, row.canRead, rollups[row.id]) {
			if project.requested[id] {
				fields[id] = notificationFieldText(encodeFormulaValue(value, false))
			}
		}
		result[row.id] = fields
	}
	return result, nil
}
