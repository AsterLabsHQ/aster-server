package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
)

// ProjectNotificationFieldsTx applies work-item formula and rollup visibility
// to the fields selected by the notification domain on the same snapshot.
func ProjectNotificationFieldsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	entries []notificationkit.FieldProjection, requested map[string]map[string]bool,
) (map[string]map[string]map[string]string, error) {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	projects := make(map[string]*notificationProjectFields, len(requested))
	for projectID, fields := range requested {
		projects[projectID] = &notificationProjectFields{
			byType: make(map[string][]Field), records: make(map[string]*recordFormulaProjectionRow), requested: fields,
		}
	}
	for _, entry := range entries {
		project := projects[entry.ProjectID]
		project.admin = entry.Admin
		record := project.records[entry.RecordID]
		if record == nil {
			record = &recordFormulaProjectionRow{
				id: entry.RecordID, typeID: entry.TypeID, values: make(map[string]json.RawMessage), readable: make(map[string]bool),
			}
			project.records[record.id] = record
		}
		field := Field{ID: entry.FieldID, Kind: entry.Kind}
		if len(entry.Formula) > 0 {
			if err := json.Unmarshal(entry.Formula, &field.Formula); err != nil {
				return nil, err
			}
		}
		if fields := project.byType[record.typeID]; !slices.ContainsFunc(fields, func(value Field) bool { return value.ID == field.ID }) {
			project.byType[record.typeID] = append(fields, field)
		}
		if entry.Readable {
			record.readable[field.ID] = true
			record.values[field.ID] = entry.Value
		}
	}
	result := make(map[string]map[string]map[string]string, len(projects))
	for projectID, project := range projects {
		access := newRecordAccess(tx, actor, projectID)
		access.admin = project.admin
		projectValues, err := project.render(ctx, access)
		if err != nil {
			return nil, err
		}
		result[projectID] = projectValues
	}
	return result, nil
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
